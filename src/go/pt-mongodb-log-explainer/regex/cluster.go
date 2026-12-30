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
	setType(types.ClusterRegexType, ClusterMap)
}

// ClusterMap holds cluster-level operational events: elections, stepdowns, rollbacks, write concern.
var ClusterMap = types.RegexMap{
	"RegexNotPrimary": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)NotPrimary|not master|not writable primary`),
		InternalRegex: regexp.MustCompile(`(?i)(NotPrimary|not master|not writable primary)`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, _ string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			return logCtx, types.SimpleDisplayer(utils.Paint(utils.YellowText, "not primary"))
		},
		Verbosity: types.Info,
	},

	"RegexWriteConcernTimeout": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)WriteConcernFailed|WriteConcernError|waiting for replication timed out|write concern`),
		InternalRegex: regexp.MustCompile(`(?i)(WriteConcernFailed|WriteConcernError|waiting for replication timed out|write concern)`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			low := strings.ToLower(line)
			if !strings.Contains(low, "writeconcernfailed") && !strings.Contains(low, "writeconcernerror") &&
				!strings.Contains(low, "waiting for replication timed out") && !strings.Contains(logMessage(line), "write concern") {
				return logCtx, nil
			}
			return logCtx, types.SimpleDisplayer(utils.Paint(utils.YellowText, "write concern"))
		},
		Verbosity: types.Info,
	},

	"RegexStepDown": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)stepped down|Stepping down|Attempting to step down|"oldState"\s*:\s*"PRIMARY"|from PRIMARY`),
		InternalRegex: regexp.MustCompile(`(?i)(stepped down|Stepping down|Attempting to step down|"oldState"\s*:\s*"PRIMARY"|from PRIMARY)`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			msg := logMessage(line)
			switch {
			case strings.HasPrefix(msg, "attempting to step down"), strings.HasPrefix(msg, "stepping down the replicationcoordinator"):
				// The command can fail, and every node writes the shutdown line.
				logCtx.StepDownPending = logCtx.State() == "" || logCtx.IsPrimary()
				return logCtx, nil
			case msg == "replica set state transition", strings.HasPrefix(msg, "transition to"):
				if !logCtx.StepDownPending {
					return logCtx, nil
				}
				logCtx.StepDownPending = false
			case !strings.Contains(msg, "stepped down") && !strings.Contains(msg, "stepping down"):
				return logCtx, nil
			default:
				logCtx.StepDownPending = false
				if strings.Contains(msg, "primary") {
					logCtx.SetState("SECONDARY")
				}
			}
			return logCtx, types.SimpleDisplayer(utils.Paint(utils.YellowText, "step down"))
		},
		Verbosity: types.Info,
	},

	"RegexElection": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)election|voteRequest|election succeeded|election failed`),
		InternalRegex: regexp.MustCompile(`(?i)(election|voteRequest)`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			msg := logMessage(line)
			if strings.Contains(msg, "not starting an election") || strings.Contains(msg, "electiontimeout") || !isReplLine(line) ||
				!(strings.Contains(msg, "election") || strings.Contains(msg, "vote")) {
				return logCtx, nil
			}
			return logCtx, types.SimpleDisplayer("election activity")
		},
		Verbosity: types.Info,
	},

	"RegexRollbackEvent": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)rollback|Rolling back`),
		InternalRegex: regexp.MustCompile(`(?i)(rollback|Rolling back)`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, line string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			low := logMessage(line)
			// Startup lines talk about the rollback ID. That is not a rollback.
			if strings.Contains(low, "rollback id") || strings.Contains(low, "rollbackid") ||
				strings.Contains(low, "rollback.id") || strings.Contains(low, "system.rollback") ||
				strings.Contains(low, "rollback to stable") || !isReplLine(line) ||
				!(strings.Contains(low, "rollback") || strings.Contains(low, "rolling back")) {
				return logCtx, nil
			}
			// The state column follows the state transition lines, not this message.
			return logCtx, types.SimpleDisplayer(utils.Paint(utils.RedText, "rollback"))
		},
		Verbosity: types.Info,
	},
}
