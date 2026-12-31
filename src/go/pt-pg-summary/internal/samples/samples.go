// This program is copyright 2019-2026 Percona LLC and/or its affiliates.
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

package samples

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const Internal = "pt-summary-internal"

type Rows struct {
	Columns []string    `json:"columns,omitempty"`
	Rows    [][]*string `json:"rows,omitempty"`
	Error   string      `json:"error,omitempty"`
}

func (r *Rows) Col(name string) int {
	if r == nil {
		return -1
	}
	for i, c := range r.Columns {
		if c == name {
			return i
		}
	}
	return -1
}

func (r *Rows) Get(row int, col string) *string {
	i := r.Col(col)
	if i < 0 || row < 0 || row >= len(r.Rows) || i >= len(r.Rows[row]) {
		return nil
	}
	return r.Rows[row][i]
}

type Dir struct {
	path   string
	mu     sync.Mutex
	closed bool
}

func Create(path string) (*Dir, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, fmt.Errorf("cannot create %s: %w", path, err)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if len(entries) > 0 {
		return nil, errors.New("--save-samples directory isn't empty, halting")
	}
	f, err := os.CreateTemp(path, "test")
	if err != nil {
		return nil, fmt.Errorf("cannot write to %s: %w", path, err)
	}
	f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return nil, fmt.Errorf("cannot remove %s: %w", f.Name(), err)
	}
	return &Dir{path: path}, nil
}

func CreateTemp() (*Dir, error) {
	path, err := os.MkdirTemp("", "pt-pg-summary-")
	if err != nil {
		return nil, fmt.Errorf("cannot create a temporary directory: %w", err)
	}
	return &Dir{path: path}, nil
}

func Open(path string) (*Dir, error) {
	d := &Dir{path: path}
	if _, err := d.ReadInternal(); err != nil {
		if _, serverErr := d.ReadRows("server"); serverErr != nil {
			return nil, fmt.Errorf("%s is not a samples directory: %w", path, err)
		}
	}
	return d, nil
}

func (d *Dir) Remove() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return os.RemoveAll(d.path)
}

func (d *Dir) WriteRows(name string, r *Rows) error {
	b, err := encodeRows(r)
	if err != nil {
		return fmt.Errorf("cannot encode sample %s: %w", name, err)
	}
	return d.WriteRaw(name, b)
}

func (d *Dir) ReadRows(name string) (*Rows, error) {
	b, err := d.ReadRaw(name)
	if err != nil {
		return nil, err
	}
	r := &Rows{}
	if err := json.Unmarshal(b, r); err != nil {
		return nil, fmt.Errorf("cannot decode sample %s: %w", name, err)
	}
	return r, nil
}

func (d *Dir) WriteRaw(name string, b []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("the samples directory is removed")
	}
	if err := os.WriteFile(filepath.Join(d.path, name), b, 0o600); err != nil {
		return fmt.Errorf("cannot write sample %s: %w", name, err)
	}
	return nil
}

func (d *Dir) ReadRaw(name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(d.path, name))
	if err != nil {
		return nil, fmt.Errorf("cannot read sample %s: %w", name, err)
	}
	return b, nil
}

func (d *Dir) PerDB(source string) (map[string]*Rows, error) {
	entries, err := os.ReadDir(d.path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", d.path, err)
	}
	prefix := source + "@"
	out := map[string]*Rows{}
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		db, err := url.PathUnescape(suffix)
		if err != nil {
			continue
		}
		r, err := d.ReadRows(e.Name())
		if err != nil {
			r = &Rows{Error: err.Error()}
		}
		out[db] = r
	}
	return out, nil
}

func (d *Dir) Keys(source string) ([]string, error) {
	entries, err := os.ReadDir(d.path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", d.path, err)
	}
	prefix := source + "@"
	var out []string
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		key, err := url.PathUnescape(suffix)
		if err != nil {
			continue
		}
		out = append(out, key)
	}
	return out, nil
}

func (d *Dir) WriteInternal(kv [][2]string) error {
	var b strings.Builder
	for _, p := range kv {
		b.WriteString(p[0] + " " + p[1] + "\n")
	}
	return d.WriteRaw(Internal, []byte(b.String()))
}

func (d *Dir) ReadInternal() (map[string]string, error) {
	b, err := d.ReadRaw(Internal)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" {
			continue
		}
		k, v, _ := strings.Cut(line, " ")
		out[k] = v
	}
	return out, nil
}

func FileName(source, db string) string {
	var b strings.Builder
	b.WriteString(source + "@")
	for i := 0; i < len(db); i++ {
		switch c := db[i]; c {
		case '/', '%', 0:
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

type PidFile struct {
	PID       int
	DataDir   string
	Port      int
	SocketDir string
}

func ParsePidFile(b []byte) (PidFile, bool) {
	lines := strings.Split(string(b), "\n")
	if len(lines) < 4 {
		return PidFile{}, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil {
		return PidFile{}, false
	}
	port, err := strconv.Atoi(strings.TrimSpace(lines[3]))
	if err != nil {
		return PidFile{}, false
	}
	pf := PidFile{PID: pid, DataDir: strings.TrimSpace(lines[1]), Port: port}
	if len(lines) > 4 {
		pf.SocketDir = strings.TrimSpace(lines[4])
	}
	return pf, true
}

func CmdlineSetting(args []string, short, setting string) string {
	found := ""
	for i := 1; i < len(args); i++ {
		var opt string
		switch a := args[i]; {
		case short != "" && a == short && i+1 < len(args):
			i++
			found = args[i]
			continue
		case short != "" && strings.HasPrefix(a, short):
			found = a[len(short):]
			continue
		case a == "-c" && i+1 < len(args):
			i++
			opt = args[i]
		case strings.HasPrefix(a, "-c"), strings.HasPrefix(a, "--"):
			opt = a[2:]
		default:
			continue
		}
		if name, value, ok := strings.Cut(opt, "="); ok && strings.EqualFold(strings.ReplaceAll(name, "-", "_"), setting) {
			found = value
		}
	}
	return found
}

func CmdlineOption(args []string, flag string) string {
	for i := 1; i < len(args); i++ {
		if args[i] == flag {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if v, ok := strings.CutPrefix(args[i], flag); ok && v != "" {
			return v
		}
	}
	return ""
}

const (
	ConfigHidden = "config_file is not visible to this role"
	SlowQuery    = "query took longer than 60 s"
)

var (
	passwordRE     = regexp.MustCompile(`(?i)password[\s\v]*=[\s\v]*`)
	doubleQuotedRE = regexp.MustCompile(`(?s)^"(?:[^"\\]|\\.)*"`)
	uriRE          = regexp.MustCompile(`(?i)^postgres(?:ql)?://`)
	uriParameterRE = regexp.MustCompile(`(?i)(password=)[^&]*`)
	uriQueryRE     = regexp.MustCompile(`(?i)(?:(")postgres(?:ql)?://[^"]*|(')postgres(?:ql)?://[^']*|postgres(?:ql)?://[^\s\v]*)[?&](?:ssl)?$`)
	uriPasswordREs = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^(postgres(?:ql)?://[^:@/]*:)[^@/]*@`),
		regexp.MustCompile(`(?i)^([\w.#=\s\v]*'postgres(?:ql)?://(?:[^:@/'\\]|'\\''|''|\\.)*:)(?:[^@/'\\]|'\\''|''|\\.)*@`),
		regexp.MustCompile(`(?i)("postgres(?:ql)?://[^:@/"]*:)[^@/"]*@`),
		regexp.MustCompile(`(?i)('postgres(?:ql)?://[^:@/']*:)[^@/']*@`),
		regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:@/\s\v]*:)[^@/\s\v]*@`),
	}
	secretNameRE = regexp.MustCompile(`(?i)password|passphrase`)
	publicNames  = map[string]bool{
		"password_encryption":                    true,
		"md5_password_warnings":                  true,
		"ssl_passphrase_command_supports_reload": true,
	}
)

func IsSecretSetting(name string) bool {
	return secretNameRE.MatchString(name) && !publicNames[strings.ToLower(name)]
}

func MaskArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = MaskSecrets(a)
	}
	for i := 1; i < len(out); i++ {
		switch a := out[i]; {
		case a == "-c" && i+1 < len(out):
			i++
			out[i] = maskArgOption(out[i])
		case strings.HasPrefix(a, "--"):
			if strings.Contains(a, "=") {
				out[i] = "--" + maskArgOption(a[2:])
			} else if isSecretArg(a[2:]) && i+1 < len(out) {
				i++
				out[i] = "xxx"
			}
		case strings.HasPrefix(a, "-c"):
			out[i] = "-c" + maskArgOption(a[2:])
		}
	}
	return out
}

func maskArgOption(opt string) string {
	name, value, ok := strings.Cut(opt, "=")
	switch {
	case !ok:
		return opt
	case isSecretArg(name):
		return name + "=xxx"
	}
	return name + "=" + MaskSecrets(value)
}

func isSecretArg(name string) bool {
	return IsSecretSetting(strings.ReplaceAll(name, "-", "_"))
}

func maskURIPasswords(s string) string {
	for _, re := range uriPasswordREs {
		s = re.ReplaceAllString(s, "${1}xxx@")
	}
	return s
}

func MaskSecrets(s string) string {
	s = maskURIPasswords(s)
	if uriRE.MatchString(s) {
		return uriParameterRE.ReplaceAllString(s, "${1}xxx")
	}
	matches := passwordRE.FindAllStringIndex(s, -1)
	if matches == nil {
		return s
	}
	var b strings.Builder
	pos := 0
	for _, m := range matches {
		if m[0] < pos {
			continue
		}
		b.WriteString(s[pos:m[1]])
		b.WriteString("xxx")
		end, keep := secretEnd(s[m[1]:])
		if uri := uriQueryRE.FindStringSubmatch(s[:m[0]]); uri != nil {
			end, keep = uriValueEnd(s[m[1]:], uri[1]+uri[2])
		}
		b.WriteString(keep)
		pos = m[1] + end
	}
	b.WriteString(s[pos:])
	return b.String()
}

func uriValueEnd(v, quote string) (int, string) {
	for i := range len(v) {
		last := i+1 == len(v) || isSpace(rune(v[i+1]))
		switch {
		case v[i] == '&', last && v[i:i+1] == quote:
			return i, ""
		case last && quote == "":
			value := strings.TrimRight(v[:i+1], `'"`)
			return i + 1, v[len(value) : i+1]
		}
	}
	return len(v), ""
}

func secretEnd(v string) (int, string) {
	if !strings.HasPrefix(v, "'") {
		end := len(doubleQuotedRE.FindString(v))
		for end < len(v) && !isSpace(rune(v[end])) {
			if v[end] == '\\' && end+1 < len(v) {
				end++
			}
			end++
		}
		token := strings.TrimRight(v[:end], "'")
		return end, v[len(token):end]
	}
	open := len(v) - len(strings.TrimLeft(v, "'"))
	for i := 1; i < len(v); i++ {
		switch {
		case v[i] == '\\':
			i++
		case v[i] == '\'' && (i+1 == len(v) || isSpace(rune(v[i+1]))):
			closing := i + 1 - len(strings.TrimRight(v[:i+1], "'"))
			if extra := closing - open; extra > 0 {
				return i + 1, strings.Repeat("'", extra)
			}
			return i + 1, ""
		}
	}
	return len(v), ""
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == '\v'
}

func MaskConfigLine(line string) string {
	if masked, ok := maskSecretSetting(line); ok {
		return masked
	}
	line = maskURIPasswords(line)
	m := passwordRE.FindStringIndex(line)
	if m == nil {
		return line
	}
	inQuote, _ := scanConfigLine(line, m[0])
	out := line[:m[1]] + "xxx"
	if inQuote {
		out += "'"
	}
	return out
}

func maskSecretSetting(line string) (string, bool) {
	start := len(line) - len(strings.TrimLeftFunc(line, func(r rune) bool { return r == '#' || isSpace(r) }))
	end := strings.IndexFunc(line[start:], func(r rune) bool { return r == '=' || r == '\'' || r == '#' || isSpace(r) })
	if end < 0 {
		end = len(line) - start
	}
	if end == 0 || !IsSecretSetting(line[start:start+end]) {
		return "", false
	}
	i := start + end
	for i < len(line) && isSpace(rune(line[i])) {
		i++
	}
	if i < len(line) && line[i] == '=' {
		i++
	}
	for i < len(line) && isSpace(rune(line[i])) {
		i++
	}
	if i < len(line) && line[i] == '\'' {
		return line[:i] + "'xxx'", true
	}
	return line[:i] + "xxx", true
}

func StripConfigComment(line string) string {
	if _, comment := scanConfigLine(line, len(line)); comment >= 0 {
		line = line[:comment]
	}
	return strings.TrimRightFunc(line, isSpace)
}

func scanConfigLine(line string, end int) (bool, int) {
	inQuote := false
	for i := 0; i < end; i++ {
		switch c := line[i]; {
		case inQuote && c == '\\':
			i++
		case inQuote && c == '\'' && i+1 < len(line) && line[i+1] == '\'':
			i++
		case c == '\'':
			inQuote = !inQuote
		case c == '#' && !inQuote:
			return false, i
		}
	}
	return inQuote, -1
}

const (
	configHeaderStart = "==> "
	configHeaderEnd   = " <=="
	configHeaderError = " <== error: "
)

func ConfigHeader(path, errText string) string {
	if errText != "" {
		return configHeaderStart + path + configHeaderError + errText + "\n"
	}
	return configHeaderStart + path + configHeaderEnd + "\n"
}

func ParseConfigHeader(line string) (string, string, bool) {
	rest, ok := strings.CutPrefix(line, configHeaderStart)
	if !ok {
		return "", "", false
	}
	if path, errText, found := strings.Cut(rest, configHeaderError); found {
		return path, errText, true
	}
	if path, found := strings.CutSuffix(rest, configHeaderEnd); found {
		return path, "", true
	}
	return "", "", false
}

func encodeRows(r *Rows) ([]byte, error) {
	if r.Error != "" || len(r.Rows) == 0 {
		b, err := encodeJSON(r)
		return append(b, '\n'), err
	}
	cols, err := encodeJSON(r.Columns)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(`{"columns":`)
	b.Write(cols)
	b.WriteString(",\n\"rows\":[\n")
	for i, row := range r.Rows {
		line, err := encodeJSON(row)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteString(",\n")
		}
		b.Write(line)
	}
	b.WriteString("\n]}\n")
	return b.Bytes(), nil
}

func encodeJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
