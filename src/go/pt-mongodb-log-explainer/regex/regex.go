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

package regex

import (
	"regexp"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/rs/zerolog/log"
)

var uuidFullRE = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var uuidShortRE = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}$`)
var ipv4RE = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)

const (
	groupHost = "host"
	groupPort = "port"
)

var jsonMsgRE = regexp.MustCompile(`"msg"\s*:\s*"((?:[^"\\]|\\.)*)"`)
var textPrefixRE = regexp.MustCompile(`^\S+\s+[DFEWI][0-9]?\s+(\S+)\s+\[[^\]]*\]\s+`)

var hostPortRE = regexp.MustCompile(`[a-z0-9][a-z0-9._-]*:[0-9]{2,5}\b`)

// StripHosts removes host:port from a lower-case message. A host name such as
// "election-1:27017" does not describe the event. An exit code looks the same but stays.
func StripHosts(low string) string {
	return hostPortRE.ReplaceAllStringFunc(low, func(s string) string {
		if strings.HasPrefix(s, "code:") {
			return s
		}
		return ""
	})
}

// IsReplComponent reports legacy components that write about elections and rollbacks.
// Lines without a component are accepted too.
func IsReplComponent(component string) bool {
	switch component {
	case "", "REPL", "ELECTION", "ROLLBACK", "INITSYNC", "REPL_HB", "COMMAND":
		return true
	}
	return false
}

// isReplLine is false for legacy lines of components that only quote names.
func isReplLine(line string) bool {
	m := textPrefixRE.FindStringSubmatch(line)
	return len(m) < 2 || IsReplComponent(strings.ToUpper(m[1]))
}

// logMessage returns the lower-case message of a log line, without the attributes
// of a JSON line. Attributes and quoted commands hold field and collection names
// such as "local.replset.election", which do not describe an event.
func logMessage(line string) string {
	if m := jsonMsgRE.FindStringSubmatch(line); len(m) > 1 {
		return strings.ToLower(m[1])
	}
	if m := textPrefixRE.FindStringSubmatch(line); len(m) > 1 {
		msg := StripHosts(strings.ToLower(line[len(m[0]):]))
		switch strings.ToUpper(m[1]) {
		case "COMMAND", "WRITE", "INDEX", "QUERY", "STORAGE":
			if !strings.HasPrefix(msg, "attempting to step down") {
				return ""
			}
		}
		return msg
	}
	return strings.ToLower(line)
}

func setType(t types.RegexType, regexes types.RegexMap) {
	for _, regex := range regexes {
		regex.Type = t
	}
}

func SetVerbosity(verbosity types.Verbosity, regexes types.RegexMap) {
	for _, regex := range regexes {
		regex.Verbosity = verbosity
	}
}

func AllRegexes() types.RegexMap {
	IdentsMap.Merge(TopologyMap).Merge(ReplicationMap).Merge(EventsMap).Merge(StatesMap).Merge(ClusterMap).Merge(CustomMap)
	return IdentsMap
}

func IsNodeUUID(s string) bool {
	return uuidFullRE.MatchString(s) || uuidShortRE.MatchString(s)
}

func IsMongoObjectID(s string) bool {
	b, err := regexp.MatchString(`^[a-fA-F0-9]{24}$`, s)
	if err != nil {
		log.Warn().Err(err).Str("input", s).Msg("failed to check ObjectId")
		return false
	}
	return b
}

func IsNodeIP(s string) bool {
	return ipv4RE.MatchString(s)
}
