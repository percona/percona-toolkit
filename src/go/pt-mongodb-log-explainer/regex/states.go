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
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
)

func init() {
	setType(types.StatesRegexType, StatesMap)
}

// stateMessageRE matches messages that report a state. Others only mention one, such as
// "Upon transition to SECONDARY, this field will be automatically removed".
var stateMessageRE = regexp.MustCompile(`^(?:member .*is now in state |transition to |entering .* state|replica set member state:)`)

var StatesMap = types.RegexMap{
	"RegexTransitionPrimary": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)transition to primary`),
		InternalRegex: regexp.MustCompile(`(?i)transition to primary`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			if !strings.Contains(logMessage(line), "transition to primary") {
				return logCtx, nil
			}
			logCtx.SetState("PRIMARY")
			return logCtx, types.SimpleDisplayer(utils.PaintForState("PRIMARY", "PRIMARY"))
		},
		Verbosity: types.Info,
	},

	"RegexMemberState": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)(member is now in state|transition to member state|entering .* state|Replica Set Member State:|transition to (?:SECONDARY|ARBITER|STARTUP2?|RECOVERING|ROLLBACK|REMOVED|DOWN))`),
		InternalRegex: regexp.MustCompile(`(?i)(?:in state |transition to (?:member state )?|entering |Member State:\s*)(?:RS_)?(?P<st>PRIMARY|SECONDARY|ARBITER|STARTUP2?|RECOVERING|ROLLBACK|REMOVED|DOWN)`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			st := strings.ToUpper(submatches["st"])
			if msg := logMessage(line); st == "" || !stateMessageRE.MatchString(msg) {
				return logCtx, nil
			}
			// "Member is now in state" with hostAndPort describes a peer.
			low := strings.ToLower(line)
			if strings.Contains(low, "hostandport") || strings.Contains(low, "is now in state") {
				return logCtx, types.SimpleDisplayer("peer state " + st)
			}
			logCtx.SetState(st)
			return logCtx, types.SimpleDisplayer(utils.PaintForState(st, st))
		},
		Verbosity: types.Info,
	},

	"RegexJSONNewState": &types.LogRegex{
		Regex:         regexp.MustCompile(`"newState"`),
		InternalRegex: regexp.MustCompile(`"newState"\s*:\s*"(?P<st>PRIMARY|SECONDARY|ARBITER|STARTUP2?|RECOVERING|ROLLBACK|REMOVED|DOWN)"`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			st := strings.ToUpper(submatches["st"])
			if msg := logMessage(line); msg != "replica set state transition" && msg != "member is in new state" {
				return logCtx, nil
			}
			// "Member is in new state" describes a peer. Only this node's own
			// "Replica set state transition" updates the column state.
			if strings.Contains(line, "hostAndPort") && !strings.Contains(line, "Replica set state transition") {
				return logCtx, types.SimpleDisplayer("peer state " + st)
			}
			logCtx.SetState(st)
			return logCtx, types.SimpleDisplayer(utils.PaintForState(st, st))
		},
		Verbosity: types.Info,
	},
}
