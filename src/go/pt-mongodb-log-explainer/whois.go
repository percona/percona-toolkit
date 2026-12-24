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
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/collect"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/parser"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/regex"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/translate"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
)

type whois struct {
	Search     string   `arg:"" name:"search" help:"the identifier (node name, ip, host:port, _id) to search"`
	SearchType string   `name:"type" help:"Kind of input: nodename, ip, hostport, _id. Auto-detected when possible." enum:"nodename,ip,hostport,_id,auto" default:"auto"`
	Paths      []string `arg:"" name:"paths" help:"paths of the log to use"`
	Json       bool
}

func (w *whois) Help() string {
	return fmt.Sprintf(`Resolve a hostname, host:port, IPv4, or member _id seen in mongod/mongos logs
into related names, addresses, replica sets, and ports discovered while scanning.

Usage:
  %[1]s whois 'mongo-rs0-0' *.log
  %[1]s whois '192.168.1.10' *.log
  %[1]s whois 'mongo-rs0-0:27017' --type hostport *.log
  %[1]s whois '0' --type _id *.log
`, toolname)
}

func (w *whois) Run() error {
	if w.SearchType == "auto" {
		detectAndNormalizeSearch(w)
	}
	if w.SearchType == "nodename" {
		w.Search = utils.ShortNodeName(w.Search)
	}

	paths, cleanup, err := spoolPipes(w.Paths)
	if err != nil {
		return err
	}
	defer cleanup()
	w.Paths = paths

	// Phase 1: run the grep/regex pipeline to populate the translate DB.
	_, regexErr := timelineFromPaths(w.Paths, regex.AllRegexes())

	// Phase 2: run the structured parser pipeline to extract richer MongoDB identity.
	if err := fillTranslateDB(w.Paths); err != nil {
		return err
	}
	cleanup()
	if regexErr != nil && !errors.Is(regexErr, errNoData) {
		return regexErr
	}

	if regexErr != nil && !translate.IsNodeNameKnown(w.Search) && !translate.IsNodeUUIDKnown(w.Search) && !translate.IsHostPortKnown(w.Search) {
		return errors.Wrap(regexErr, "found nothing to translate")
	}

	// Post-scan auto-detection for ambiguous 8-char inputs.
	if w.SearchType == "auto" {
		w.SearchType = resolveAmbiguous(w.Search)
		if w.SearchType == "" {
			return errors.New("could not detect the type of input. Try to provide --type. It may mean the info is unknown")
		}
	}

	if CLI.Verbosity == types.Debug {
		out, err := translate.DBToJson()
		if err != nil {
			return errors.Wrap(err, "could not dump translation structs to json")
		}
		fmt.Println(out)
	}

	log.Debug().Str("searchType", w.SearchType).Msg("whois searchType")

	out := translate.Whois(w.Search, w.SearchType)
	if !whoisFound(w.Search, w.SearchType) {
		return errors.Errorf("not found: %s", w.Search)
	}

	if w.Json {
		j, err := json.MarshalIndent(out, "", "\t")
		if err != nil {
			return err
		}
		fmt.Println(string(j))
	} else {
		fmt.Println(out)
	}
	return nil
}

func whoisFound(search, searchType string) bool {
	switch searchType {
	case "ip":
		return translate.GetNodeNameFromIP(search, time.Now()) != ""
	case "_id":
		return translate.IsNodeUUIDKnown(search)
	case "hostport":
		return translate.IsHostPortKnown(search)
	default:
		return translate.IsNodeNameKnown(search) || translate.IsNodeUUIDKnown(search)
	}
}

func isMemberID(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// isScopedMemberID matches "<replica set>/<member _id>".
func isScopedMemberID(s string) bool {
	rs, id, ok := strings.Cut(s, "/")
	return ok && rs != "" && isMemberID(id)
}

func detectAndNormalizeSearch(w *whois) {
	switch {
	case regex.IsMongoObjectID(w.Search):
		w.Search = strings.ToLower(w.Search)
		w.SearchType = "_id"
	case regex.IsNodeUUID(w.Search):
		w.Search = utils.UUIDToShortUUID(w.Search)
		w.SearchType = "_id"
	case regex.IsNodeIP(w.Search):
		w.SearchType = "ip"
	case strings.Contains(w.Search, ":"):
		w.SearchType = "hostport"
	case isScopedMemberID(w.Search):
		w.SearchType = "_id"
	case isMemberID(w.Search):
		w.SearchType = "_id"
	case len(w.Search) != 8:
		w.SearchType = "nodename"
	default:
		log.Info().Msg("input type is ambiguous; scanning files. Use --type to force nodename|ip|hostport|_id")
	}
}

func resolveAmbiguous(search string) string {
	if translate.IsNodeUUIDKnown(search) {
		return "_id"
	}
	if translate.IsNodeNameKnown(search) {
		return "nodename"
	}
	if translate.IsHostPortKnown(search) {
		return "hostport"
	}
	return ""
}

// scanWithParser runs the structured parser over every log file to populate the
// translate DB with MongoDB-specific identity (hostname, host:port, replica set).
// fillTranslateDB reads the files with the structured parser, which knows host:port,
// replica set and member identities that the regex pipeline does not extract.
func fillTranslateDB(paths []string) error {
	shown := make([]string, len(paths))
	for i, path := range paths {
		shown[i] = displayPath(path)
	}
	labels := parser.FallbackLabels(shown)
	for _, path := range paths {
		ctx := &parser.ScanContext{Label: labels[displayPath(path)]}
		var lastTS time.Time
		if err := collect.ForEachLine(path, CLI.GrepCmd, false, func(line string) error {
			ev := parser.ParseLine(path, line, ctx)
			if ev != nil && !ev.Time.IsZero() {
				lastTS = ev.Time
			}
			return nil
		}); err != nil {
			return errors.Wrapf(err, "could not read %s", displayPath(path))
		}
		if lastTS.IsZero() {
			lastTS = time.Now()
		}
		ctx.FlushToTranslateDB(lastTS)
	}
	return nil
}
