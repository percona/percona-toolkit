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
	"bufio"
	"os"
	"os/exec"
	"sort"
	"strings"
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

	for _, path := range paths {
		if err := collect.CheckLogFile(path); err != nil {
			return nil, err
		}

		localTimeline, err := scanPath(path, regexes, func(lines chan<- string) error {
			return execGrepAndIterate(path, compiledRegex, lines)
		})
		if err != nil && !CLI.ScanWithoutGrep && isRegularFile(path) {
			// grep gives up on very long lines. Read the file again without it.
			logger.Warn().Str("path", path).Err(err).Msg("grep failed, scanning the file directly")
			localTimeline, err = scanPath(path, regexes, func(lines chan<- string) error {
				return scanFileLines(path, lines)
			})
		}
		if err != nil {
			return nil, errors.Wrapf(err, "could not read %s", path)
		}
		if len(localTimeline) == 0 {
			continue
		}
		found = true
		logger.Debug().Str("path", path).Msg("finished searching")

		// Why it should not just identify using the file path:
		// so that we are able to merge files that belong to the same nodes
		// we wouldn't want them to be shown as from different nodes
		if CLI.SkipMerge {
			timeline[path] = localTimeline
		} else if CLI.MergeByDirectory {
			timeline.MergeByDirectory(path, localTimeline)
		} else {
			timeline.MergeByIdentifier(localTimeline)
		}
	}
	if !found {
		return nil, errNoData
	}
	return timeline, nil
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

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func prepareGrepArgument(regexes types.RegexMap) string {

	regexToSendSlice := regexes.Compile()

	grepRegex := "^"
	if CLI.Since != nil {
		grepRegex += "(" + regex.BetweenDateRegex(CLI.Since, false) + "|" + regex.NoDatesRegex(false) + ")"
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
	s := bufio.NewScanner(out)
	s.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for s.Scan() {
		stdout <- s.Text()
	}
	if scanErr := s.Err(); scanErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return errors.Wrap(scanErr, "grep scan")
	}

	// double-check it stopped correctly
	if err = cmd.Wait(); err != nil {
		if exiterr, ok := err.(*exec.ExitError); ok && exiterr.ExitCode() == 1 {
			return nil
		}
		return errors.Wrap(err, "grep subprocess error")
	}

	return nil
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
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for s.Scan() {
		stdout <- s.Text()
	}
	return s.Err()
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
	logCtx.FilePath = path

	for line := range grepStdout {
		line = sanitizeLine(line)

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
			continue
		}
		if CLI.Until != nil && CLI.Until.Before(timestamp) {
			for range grepStdout {
			}
			return lt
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
