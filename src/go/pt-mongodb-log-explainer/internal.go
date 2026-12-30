// This program is copyright 2023-2026 Percona LLC and/or its affiliates.
//
// THIS PROGRAM IS PROVIDED "AS IS" AND WITHOUT ANY EXPRESS OR IMPLIED
// WARRANTIES, INCLUDING, WITHOUT LIMITATION, THE IMPLIED WARRANTIES OF
// MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE.
//
// This program is free software; you can redistribute it and/or modify it under
// the terms of the GNU General Public License as published by the Free Software
// Foundation, version 2.
//
// You should have received a copy of the GNU General Public License, version 2
// along with this program; if not, see <https://www.gnu.org/licenses/>.

package main

import (
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/collect"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/regex"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
	"github.com/pkg/errors"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

var logger zerolog.Logger

func initComponentLogger() {
	logger = log.With().Str("component", "extractor").Logger()
	if CLI.Since != nil {
		logger = logger.With().Time("since", *CLI.Since).Logger()
	}
	if CLI.Until != nil {
		logger = logger.With().Time("until", *CLI.Until).Logger()
	}
}

// timelineFromPaths takes every path, search them using a list of regexes
// and organize them in a timeline that will be ready to aggregate or read
var errNoData = errors.New("could not find data")

func timelineFromPaths(paths []string, regexes types.RegexMap) (types.Timeline, error) {
	timeline := make(types.Timeline)
	found := false

	compiledRegex := prepareGrepArgument(regexes)
	var byNode []pathTimeline

	for _, path := range paths {
		if err := collect.CheckLogFile(path); err != nil {
			return nil, err
		}

		localTimeline, err := scanPath(path, regexes, func(lines chan<- string) error {
			return execGrepAndIterate(path, compiledRegex, lines)
		})
		if err != nil && !CLI.ScanWithoutGrep && isRegularFile(path) {
			// grep gives up on very long lines. Read the file again without it.
			logger.Warn().Str("path", displayPath(path)).Err(err).Msg("grep failed, scanning the file directly")
			localTimeline, err = scanPath(path, regexes, func(lines chan<- string) error {
				return scanFileLines(path, lines)
			})
		}
		if err != nil {
			return nil, errors.Wrapf(err, "could not read %s", displayPath(path))
		}
		if len(localTimeline) == 0 {
			continue
		}
		found = true
		logger.Debug().Str("path", displayPath(path)).Msg("finished searching")

		// Why it should not just identify using the file path:
		// so that we are able to merge files that belong to the same nodes
		// we wouldn't want them to be shown as from different nodes
		if CLI.SkipMerge {
			timeline[utils.StripControls(displayPath(path))] = localTimeline
		} else {
			byNode = append(byNode, pathTimeline{path, localTimeline})
		}
	}
	if !found {
		return nil, errNoData
	}
	// MergeTimeline drops a log that lies inside the time of the logs merged before it, such
	// as mongod.log.1 after mongod.log and mongod.log.2.
	sort.SliceStable(byNode, func(i, j int) bool {
		return byNode[i].lines.Start().Before(byNode[j].lines.Start())
	})
	if CLI.MergeByDirectory {
		for _, l := range byNode {
			timeline.MergeByDirectory(l.path, l.lines)
		}
		return timeline, nil
	}
	return timeline, mergeByNode(timeline, byNode, paths)
}

type pathTimeline struct {
	path  string
	lines types.LocalTimeline
}

// mergeByNode joins the logs of one node. Logs with different host names need no further
// check. Otherwise the files are read again, to show the same nodes as summary.
func mergeByNode(timeline types.Timeline, logs []pathTimeline, paths []string) error {
	sameName := false
	names := map[string]bool{}
	for _, l := range logs {
		name := ""
		if ctx := l.lines[len(l.lines)-1].LogCtx; len(ctx.OwnNames) > 0 {
			name = strings.ToLower(types.Identifier(ctx, time.Time{}))
		}
		sameName = sameName || name == "" || names[name]
		names[name] = true
	}
	var nodes map[string]nodeColumn
	if sameName {
		var err error
		if nodes, err = nodeColumns(paths); err != nil {
			return err
		}
	}
	for _, l := range logs {
		node, ok := nodes[l.path]
		if !ok {
			timeline.MergeByIdentifier(l.lines)
			continue
		}
		if len(l.lines[len(l.lines)-1].LogCtx.OwnNames) == 0 {
			l.lines.SetNode(node.Hostname, portOf(node.HostPort))
		}
		timeline[node.column] = types.MergeTimeline(timeline[node.column], l.lines)
	}
	return nil
}

// scanPath runs read in the background and classifies the lines it sends.
func scanPath(path string, regexes types.RegexMap, read func(chan<- string) error) (types.LocalTimeline, error) {
	lines := make(chan string)
	errc := make(chan error, 1)
	go func() {
		errc <- read(lines)
		close(lines)
	}()
	lt := iterateOnGrepResults(path, regexes, lines)
	return lt, <-errc
}

// spooled maps the temporary copy of a pipe to the path the user gave.
var spooled = map[string]string{}

func displayPath(path string) string {
	if original, ok := spooled[path]; ok {
		return original
	}
	return path
}

// spoolPipes copies piped input to temporary files for commands that read it twice.
// Call the returned function before printing: a closed output pipe ends the process.
func spoolPipes(paths []string) ([]string, func(), error) {
	var dir string
	cleanup := func() {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
	}
	out := make([]string, len(paths))
	for i, path := range paths {
		out[i] = path
		if err := collect.CheckLogFile(path); err != nil {
			cleanup()
			return nil, nil, err
		}
		if isRegularFile(path) {
			continue
		}
		if dir == "" {
			var err error
			if dir, err = os.MkdirTemp("", toolname); err != nil {
				return nil, nil, errors.Wrap(err, "cannot copy the piped log to a temporary file")
			}
			interrupted := make(chan os.Signal, 1)
			signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
			go func() {
				<-interrupted
				cleanup()
				os.Exit(1)
			}()
		}
		out[i] = filepath.Join(dir, strconv.Itoa(i)+".log")
		spooled[out[i]] = path
		if err := copyFile(path, out[i]); err != nil {
			cleanup()
			return nil, nil, errors.Wrapf(err, "could not read %s", path)
		}
	}
	return out, cleanup, nil
}

func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func prepareGrepArgument(regexes types.RegexMap) string {

	regexToSendSlice := regexes.Compile()

	grepRegex := "^"
	if CLI.Since != nil {
		// The filter compares dates as text. A log can use any UTC offset, so start a
		// day early. The exact time is checked on each line later.
		day := CLI.Since.UTC().AddDate(0, 0, -1)
		grepRegex += "(" + regex.BetweenDateRegex(&day, false) + "|" + regex.NoDatesRegex(false) + ")"
	}
	grepRegex += ".*"
	grepRegex += "(" + strings.Join(regexToSendSlice, "|") + ")"
	logger.Debug().Str("grepArg", grepRegex).Msg("compiled grep arguments")
	return grepRegex
}

func execGrepAndIterate(path, compiledRegex string, stdout chan<- string) error {

	// A first pass is done, with every regexes we want compiled in a single one.

	/*
		Regular grep is actually used

		There are no great alternatives, even less as golang libraries.
		grep itself do not have great alternatives: they are less performant for common use-cases, or are not easily portable, or are costlier to execute.
		grep is everywhere, grep is good enough, it even enable to use the stdout pipe.

		The usual bottleneck with grep is that it is single-threaded, but we actually benefit
		from a sequential scan here as we will rely on the log order.

		Also, being sequential also ensure this program is light enough to run without too much impacts
		It also helps to be transparent and not provide an obscure tool that work as a blackbox
	*/
	if CLI.ScanWithoutGrep {
		return scanFileLines(path, stdout)
	}

	cmd := exec.Command(CLI.GrepCmd, "-a", "-P", compiledRegex, "--", collect.GrepPath(path))
	cmd.Env = collect.GrepEnv()
	cmd.Stdin = os.Stdin // for /dev/stdin

	out, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Wrap(err, "could not open stdout pipe")
	}
	defer out.Close()

	err = cmd.Start()
	if err != nil {
		return errors.Wrapf(err, "failed to search in %s", path)
	}

	// grep treatment
	if scanErr := collect.ScanLines(out, path, send(stdout)); scanErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return errors.Wrap(scanErr, "grep scan")
	}

	// double-check it stopped correctly
	if err = cmd.Wait(); err != nil {
		if exiterr, ok := err.(*exec.ExitError); ok && exiterr.ExitCode() == 1 {
			return nil
		}
		return errors.Errorf("grep: %v", err)
	}

	return nil
}

func send(lines chan<- string) func(string) error {
	return func(line string) error {
		lines <- line
		return nil
	}
}

func scanFileLines(path string, stdout chan<- string) error {
	if err := collect.CheckLogFile(path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return collect.ScanLines(f, path, send(stdout))
}

func sanitizeLine(s string) string {
	if len(s) > 0 && s[0] == '\t' {
		return s[1:]
	}
	return s
}

func sortedRegexKeys(regexes types.RegexMap) []string {
	keys := make([]string, 0, len(regexes))
	for key := range regexes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// iterateOnGrepResults will take line by line each logs that matched regex
// it will iterate on every regexes in slice, and apply the handler for each
// it also filters out --since and --until rows
func iterateOnGrepResults(path string, regexes types.RegexMap, grepStdout <-chan string) types.LocalTimeline {

	var (
		lt        types.LocalTimeline
		displayer types.LogDisplayer
		timestamp time.Time
	)
	logCtx := types.NewLogCtx()
	logCtx.FilePath = utils.StripControls(displayPath(path))

	for line := range grepStdout {
		// Names and messages taken from the line are printed later.
		line = utils.StripControls(sanitizeLine(line))

		var date *types.Date
		t, layout, ok := regex.SearchDateFromLog(line)
		if ok {
			// diff between date and timestamp:
			// timestamp is an internal usage to handle translations, it must be non-empty
			// date is something that will be displayed ultimately, it can empty
			date = types.NewDate(t, layout)
			timestamp = t
		} // else, keep the previous timestamp

		// If it's recentEnough, it means we already validated a log: every next logs necessarily happened later
		// this is useful because not every logs have a date attached, and some without date are very useful
		if CLI.Since != nil && CLI.Since.After(timestamp) {
			// Not shown, but it tells the node name, version and state at that point.
			for _, key := range sortedRegexKeys(regexes) {
				if regexes[key].Regex.MatchString(line) && !utils.SliceContains(CLI.ExcludeRegexes, key) {
					logCtx, _ = regexes[key].Handle(logCtx, line, timestamp)
				}
			}
			continue
		}
		if CLI.Until != nil && CLI.Until.Before(timestamp) {
			// Keep reading: a clock that steps back can bring later lines into the window.
			continue
		}

		filetype := regex.FileType(line, false)
		logCtx.FileType = filetype

		// We have to find again what regex worked to get this log line
		// it can match multiple regexes
		for _, key := range sortedRegexKeys(regexes) {
			regex := regexes[key]
			if !regex.Regex.MatchString(line) || utils.SliceContains(CLI.ExcludeRegexes, key) {
				continue
			}
			logCtx, displayer = regex.Handle(logCtx, line, timestamp)
			li := types.NewLogInfo(date, displayer, line, regex, key, logCtx, filetype)
			lt = lt.Add(li)
		}

	}
	return lt
}
