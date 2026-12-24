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

package types

import (
	"fmt"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/translate"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
)

type Verbosity int

const (
	Info Verbosity = iota
	// DebugContext includes findings that are usually not relevant to show but useful to create the log context (eg: how we found the local address)
	DebugContext
	Debug
)

// LogInfo is to store a single event in log. This is something that should be displayed ultimately, this is what we want when we launch this tool
type LogInfo struct {
	Date            *Date
	displayer       LogDisplayer // what to show
	Log             string       // the raw log
	RegexType       RegexType
	RegexUsed       string
	LogCtx          LogCtx // the context is copied for each logInfo, so that it is easier to handle some info (current state), and this is also interesting to check how it evolved
	Verbosity       Verbosity
	RepetitionCount int
	extraNotes      map[string]string
}

func NewLogInfo(date *Date, displayer LogDisplayer, log string, regex *LogRegex, regexkey string, logCtx LogCtx, filetype string) LogInfo {
	li := LogInfo{
		Date:       date,
		Log:        log,
		displayer:  displayer,
		LogCtx:     logCtx,
		RegexType:  regex.Type,
		RegexUsed:  regexkey,
		Verbosity:  regex.Verbosity,
		extraNotes: map[string]string{},
	}
	if filetype != MongoLogFileType && filetype != "" {
		li.extraNotes["filetype"] = filetype
	}
	return li
}

func (li *LogInfo) Msg(logCtx LogCtx) string {
	if li.displayer == nil {
		return ""
	}
	msg := ""
	if li.RepetitionCount > 0 {
		msg += utils.Paint(utils.BlueText, fmt.Sprintf("(repeated x%d)", li.RepetitionCount))
	}
	msg += li.displayer(logCtx)
	for _, note := range li.extraNotes {
		msg += utils.Paint(utils.BlueText, fmt.Sprintf("(%s)", note))
	}
	return msg
}

// IsDuplicatedEvent will aim to keep 2 occurrences of the same event
// To be considered duplicated, they must be from the same regexes and have the same message
func (current *LogInfo) IsDuplicatedEvent(base, previous LogInfo) bool {
	return base.RegexUsed == previous.RegexUsed &&
		base.displayer != nil && previous.displayer != nil && current.displayer != nil &&
		base.displayer(base.LogCtx) == previous.displayer(previous.LogCtx) &&
		previous.RegexUsed == current.RegexUsed &&
		previous.displayer(previous.LogCtx) == current.displayer(current.LogCtx)
}

type Date struct {
	Time        time.Time
	DisplayTime string
	Layout      string
}

func NewDate(t time.Time, layout string) *Date {
	return &Date{
		Time:        t,
		Layout:      layout,
		DisplayTime: t.Format(layout),
	}
}

// LogDisplayer is the handler to generate messages thanks to a context
// The context in parameters should be as updated as possible
type LogDisplayer func(LogCtx) string

// SimpleDisplayer satisfies LogDisplayer and ignores any context received
func SimpleDisplayer(s string) LogDisplayer {
	return func(_ LogCtx) string { return s }
}

func FormatByIPDisplayer(layout, ip string, date time.Time) LogDisplayer {
	return func(_ LogCtx) string {
		return fmt.Sprintf(layout, translate.SimplestInfoFromIP(ip, date))
	}
}

func FormatByHashDisplayer(layout, hash string, date time.Time) LogDisplayer {
	return func(_ LogCtx) string {
		return fmt.Sprintf(layout, translate.SimplestInfoFromHash(hash, date))
	}
}
