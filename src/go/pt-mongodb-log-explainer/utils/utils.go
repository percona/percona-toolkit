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

package utils

import (
	"fmt"
	"hash/fnv"
	"strings"
	"unicode"

	"k8s.io/utils/net"
)

// Color is given its own type for safe function signatures
type Color string

// Color codes interpreted by the terminal
// NOTE: all codes must be of the same length or they will throw off the field alignment of tabwriter
const (
	ResetText         Color = "\x1b[0000m"
	BrightText        Color = "\x1b[0001m"
	RedText           Color = "\x1b[0031m"
	GreenText         Color = "\x1b[0032m"
	YellowText        Color = "\x1b[0033m"
	BlueText          Color = "\x1b[0034m"
	MagentaText       Color = "\x1b[0035m"
	CyanText          Color = "\x1b[0036m"
	WhiteText         Color = "\x1b[0037m"
	DefaultText       Color = "\x1b[0039m"
	BrightRedText     Color = "\x1b[1;31m"
	BrightGreenText   Color = "\x1b[1;32m"
	BrightYellowText  Color = "\x1b[1;33m"
	BrightBlueText    Color = "\x1b[1;34m"
	BrightMagentaText Color = "\x1b[1;35m"
	BrightCyanText    Color = "\x1b[1;36m"
	BrightWhiteText   Color = "\x1b[1;37m"
)

var colorsToTextColor = map[string]Color{
	"yellow": YellowText,
	"green":  GreenText,
	"red":    RedText,
}

var SkipColor bool

// Color implements the Stringer interface for interoperability with string
func (c *Color) String() string {
	return string(*c)
}

func Paint(color Color, value string) string {
	if SkipColor {
		return value
	}
	if color == "" {
		return value
	}
	return fmt.Sprintf("%v%v%v", color, value, ResetText)
}

// distinctNodeColors assigns a stable, distinct color per node label for multi-column views.
var distinctNodeColors = []Color{
	BrightCyanText, BrightMagentaText, BrightBlueText, BrightGreenText, BrightYellowText, BrightWhiteText,
}

// NodeHue returns a terminal color for a node identifier (hostname / short name).
func NodeHue(label string) Color {
	if label == "" || label == "-" {
		return WhiteText
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(label))
	return distinctNodeColors[h.Sum32()%uint32(len(distinctNodeColors))]
}

func PaintForState(text, state string) string {

	c := ColorForState(state)
	if c != "" {
		return Paint(colorsToTextColor[c], text)
	}

	return text
}

func ColorForState(state string) string {
	switch strings.ToUpper(state) {
	case "ROLLBACK", "STARTUP", "STARTUP2", "RECOVERING", "ARBITER":
		return "yellow"
	case "PRIMARY", "SECONDARY":
		return "green"
	case "DOWN", "REMOVED", "UNKNOWN":
		return "red"
	default:
		return ""
	}
}

func SliceContains(s []string, str string) bool {
	for _, v := range s {
		if v == str {
			return true
		}
	}
	return false
}

func SliceMergeDeduplicate(s, s2 []string) []string {
	for _, str := range s2 {
		if !SliceContains(s, str) {
			s = append(s, str)
		}
	}
	return s
}

// StringsReplaceReversed is similar to strings.Replace, but replacing the
// right-most elements instead of left-most
func StringsReplaceReversed(s, old, new string, n int) string {

	s2 := s
	stop := len(s)

	for i := 0; i < n; i++ {
		stop = strings.LastIndex(s[:stop], old)

		s2 = (s[:stop]) + new + s2[stop+len(old):]
	}
	return s2
}

func UUIDToShortUUID(uuid string) string {
	split := strings.Split(uuid, "-")
	if len(split) != 5 {
		return uuid
	}
	return split[0] + "-" + split[3]
}

// SplitHostPort splits "host:port". The port is empty when there is none. An IPv6 address
// keeps its brackets, and gets them when the log has none.
func SplitHostPort(s string) (host, port string) {
	if strings.HasPrefix(s, "[") {
		if end := strings.IndexByte(s, ']'); end > 0 {
			return s[:end+1], strings.TrimPrefix(s[end+1:], ":")
		}
	}
	if strings.Count(s, ":") > 1 {
		return "[" + s + "]", ""
	}
	host, port, _ = strings.Cut(s, ":")
	return host, port
}

// ShortNodeName helps reducing the node name when it is the default value (node hostname)
// It only keeps the top-level domain
func ShortNodeName(s string) string {
	// for the rare case of having IPs set as node names
	if net.IsIPv4String(s) || strings.Contains(s, ":") {
		return s
	}
	before, _, _ := strings.Cut(s, ".")
	return before
}

// StripControls removes characters that a terminal acts on instead of printing: C0 and
// C1 control characters, and the Unicode marks that reverse the text direction.
func StripControls(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.IsControl(r), r == '\u200e', r == '\u200f', r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
			return -1
		}
		return r
	}, s)
}
