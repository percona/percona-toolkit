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

//go:build linux

package collect

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/process"
	log "github.com/sirupsen/logrus"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const thpPath = "/sys/kernel/mm/transparent_hugepage/enabled"

var (
	hostProcessNames = map[string]bool{"postgres": true, "postmaster": true, "patroni": true, "repmgrd": true}
	localSocketDirs  = []string{"/run/postgresql", "/var/run/postgresql", "/tmp"}
)

type check int

const (
	cannot check = iota
	no
	yes
)

type hostProcess struct {
	proc    *process.Process
	ppid    int32
	cmdline []string
}

type postmaster struct {
	proc    *process.Process
	cmdline []string
	dataDir string
	pidFile []byte
	pf      *samples.PidFile
}

func collectHost(dir *samples.Dir, srv ServerInfo, opts Options) (string, postmasterInfo) {
	procs, pms, patroniProcs, listed := listProcesses()
	locality, reason := decideLocality(srv, opts, pms, listed)
	log.Infof("Server locality: %s (%s)", locality, reason)
	if locality != "local" {
		return locality, postmasterInfo{}
	}

	if err := dir.WriteRows("processes", procs); err != nil {
		log.Warnf("%s", err)
	}
	collectPatroni(dir, patroniProcs)
	write := func(name string, b []byte) {
		if err := dir.WriteRaw(name, b); err != nil {
			log.Warnf("%s", err)
		}
	}
	for _, pm := range pms {
		if pm.dataDir == "" {
			log.Infof("Cannot find the data directory of postmaster %d", pm.proc.Pid)
		}
		name := samples.FileName("postmaster.pid", strconv.Itoa(int(pm.proc.Pid)))
		content := pm.pidFile
		if content == nil {
			content = []byte(samples.MaskSecrets(strings.Join(samples.MaskArgs(pm.cmdline), " ")) + "\n")
		}
		write(name, content)
	}

	var info postmasterInfo
	if pm := reportedPostmaster(srv, pms); pm == nil {
		log.Infof("Cannot tell which postmaster serves port %d", srv.Port)
	} else {
		info = postmasterInfo{pid: int(pm.proc.Pid), dataDir: pm.dataDir, configFile: cmdlineConfigFile(pm.cmdline)}
		if b, ok := executable(pm); ok {
			write("executable", b)
		}
	}

	if b, err := os.ReadFile(thpPath); err != nil {
		log.Infof("Cannot read %s: %s", thpPath, err)
	} else {
		write("thp", b)
	}
	return locality, info
}

func cmdlineConfigFile(args []string) string {
	file := ""
	for i := 1; i < len(args); i++ {
		var opt string
		switch a := args[i]; {
		case a == "-c" && i+1 < len(args):
			i++
			opt = args[i]
		case strings.HasPrefix(a, "-c"), strings.HasPrefix(a, "--"):
			opt = a[2:]
		default:
			continue
		}
		if name, value, ok := strings.Cut(opt, "="); ok && strings.EqualFold(strings.ReplaceAll(name, "-", "_"), "config_file") {
			file = value
		}
	}
	if !filepath.IsAbs(file) {
		return ""
	}
	return file
}

func hostRoot(pid int) string {
	if pid == 0 {
		return ""
	}
	return filepath.Join("/proc", strconv.Itoa(pid), "root")
}

func listProcesses() (*samples.Rows, []*postmaster, []hostProcess, bool) {
	procs, err := process.Processes()
	if err != nil {
		log.Infof("Cannot list the processes: %s", err)
		return &samples.Rows{Error: err.Error()}, nil, nil, false
	}

	var found []hostProcess
	isPG := map[int32]bool{}
	for _, p := range procs {
		name, err := p.Name()
		if err != nil {
			continue
		}
		cmdline, err := p.CmdlineSlice()
		if err != nil || !isHostProcess(name, cmdline) {
			continue
		}
		ppid, err := p.Ppid()
		if err != nil {
			continue
		}
		found = append(found, hostProcess{proc: p, ppid: ppid, cmdline: cmdline})
		if name == "postgres" || name == "postmaster" {
			isPG[p.Pid] = true
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].proc.Pid < found[j].proc.Pid })

	rows := &samples.Rows{Columns: []string{"pid", "ppid", "cmdline"}}
	var pms []*postmaster
	var patroniProcs []hostProcess
	for _, hp := range found {
		if isPatroni(hp) {
			patroniProcs = append(patroniProcs, hp)
		}
		pid := strconv.Itoa(int(hp.proc.Pid))
		ppid := strconv.Itoa(int(hp.ppid))
		cmd := samples.MaskSecrets(strings.Join(samples.MaskArgs(hp.cmdline), " "))
		rows.Rows = append(rows.Rows, []*string{&pid, &ppid, &cmd})
		if isPG[hp.proc.Pid] && !isPG[hp.ppid] {
			pms = append(pms, newPostmaster(hp.proc, hp.cmdline))
		}
	}
	return rows, pms, patroniProcs, true
}

func isHostProcess(name string, cmdline []string) bool {
	if hostProcessNames[name] {
		return true
	}
	if len(cmdline) > 0 && hostProcessNames[filepath.Base(cmdline[0])] {
		return true
	}
	return strings.HasPrefix(name, "python") && len(cmdline) > 1 && hostProcessNames[filepath.Base(cmdline[1])]
}

func newPostmaster(p *process.Process, cmdline []string) *postmaster {
	pm := &postmaster{proc: p, cmdline: cmdline}
	procDir := filepath.Join("/proc", strconv.Itoa(int(p.Pid)))
	type candidate struct{ dir, file string }
	inRoot := func(d string) candidate {
		return candidate{dir: d, file: filepath.Join(procDir, "root", d, "postmaster.pid")}
	}
	var dirs []candidate
	if d := samples.CmdlineOption(cmdline, "-D"); filepath.IsAbs(d) {
		dirs = append(dirs, inRoot(d))
	}
	if d, err := p.Cwd(); err == nil && filepath.IsAbs(d) {
		dirs = append(dirs, candidate{dir: d, file: filepath.Join(procDir, "cwd", "postmaster.pid")})
	}
	if env, err := p.Environ(); err == nil {
		for _, kv := range env {
			if d, ok := strings.CutPrefix(kv, "PGDATA="); ok && filepath.IsAbs(d) {
				dirs = append(dirs, inRoot(d))
			}
		}
	}
	ownPID := namespacePID(procDir, int(p.Pid))
	for _, c := range dirs {
		b, err := os.ReadFile(c.file)
		if err != nil {
			log.Debugf("Cannot read the postmaster.pid of postmaster %d: %s", p.Pid, err)
			continue
		}
		pf, ok := samples.ParsePidFile(b)
		if !ok || pf.PID != ownPID {
			log.Debugf("%s does not belong to postmaster %d", c.file, p.Pid)
			continue
		}
		pm.pidFile, pm.pf, pm.dataDir = b, &pf, filepath.Clean(c.dir)
		if filepath.IsAbs(pf.DataDir) {
			pm.dataDir = filepath.Clean(pf.DataDir)
		}
		return pm
	}
	if len(dirs) > 0 {
		pm.dataDir = filepath.Clean(dirs[0].dir)
	}
	return pm
}

func namespacePID(procDir string, pid int) int {
	b, err := os.ReadFile(filepath.Join(procDir, "status"))
	if err != nil {
		return pid
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "NSpid:"); ok {
			if f := strings.Fields(v); len(f) > 0 {
				if n, err := strconv.Atoi(f[len(f)-1]); err == nil {
					return n
				}
			}
		}
	}
	return pid
}

func decideLocality(srv ServerInfo, opts Options, pms []*postmaster, listed bool) (string, string) {
	if opts.ViaSocket {
		return "local", "connected over a Unix socket"
	}
	byPidFile := matchPidFiles(srv, pms, listed)
	if byPidFile == yes {
		return "local", "a postmaster.pid matches the data directory and port"
	}
	bySocket := matchSocketFile(srv)
	if bySocket == yes {
		return "local", "loopback address and a local socket file for the port"
	}
	if byPidFile == cannot && bySocket == cannot {
		return "unknown", "cannot read the postmaster.pid files or the data directory, and no local socket file proves it"
	}
	return "remote", "no local postmaster or socket file matches"
}

func matchPidFiles(srv ServerInfo, pms []*postmaster, listed bool) check {
	if !listed || srv.DataDir == "" || srv.Port == 0 {
		return cannot
	}
	result := no
	for _, pm := range pms {
		if pm.pf == nil {
			result = cannot
			continue
		}
		if pm.pf.Port == srv.Port && samePath(pm.pf.DataDir, srv.DataDir) {
			return yes
		}
	}
	return result
}

func matchSocketFile(srv ServerInfo) check {
	ip := net.ParseIP(srv.Addr)
	if ip == nil || !ip.IsLoopback() || srv.Port == 0 {
		return cannot
	}
	result := no
	if len(srv.SocketDirs) == 0 {
		result = cannot
	}
	name := ".s.PGSQL." + strconv.Itoa(srv.Port)
	for _, d := range append(append([]string{}, localSocketDirs...), srv.SocketDirs...) {
		fi, err := os.Stat(filepath.Join(d, name))
		switch {
		case err == nil && fi.Mode()&fs.ModeSocket != 0:
			return yes
		case errors.Is(err, fs.ErrPermission):
			result = cannot
		}
	}
	return result
}

func reportedPostmaster(srv ServerInfo, pms []*postmaster) *postmaster {
	var candidates []*postmaster
	for _, pm := range pms {
		dataDir := pm.dataDir
		port, _ := strconv.Atoi(samples.CmdlineOption(pm.cmdline, "-p"))
		if pm.pf != nil {
			dataDir, port = pm.pf.DataDir, pm.pf.Port
		}
		dirKnown := dataDir != "" && srv.DataDir != ""
		portKnown := port != 0 && srv.Port != 0
		switch {
		case dirKnown && !samePath(dataDir, srv.DataDir), portKnown && port != srv.Port, !dirKnown && !portKnown:
			continue
		case dirKnown && portKnown && pm.pf != nil:
			return pm
		}
		candidates = append(candidates, pm)
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	return nil
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

const notRunInContainer = "(not run: postmaster in a container)"

func executable(pm *postmaster) ([]byte, bool) {
	procDir := filepath.Join("/proc", strconv.Itoa(int(pm.proc.Pid)))
	link := filepath.Join(procDir, "exe")
	exe, err := os.Readlink(link)
	if err != nil || exe == "" {
		log.Infof("Cannot read the executable of postmaster %d: %v", pm.proc.Pid, err)
		return nil, false
	}
	out := []byte(exe + "\n")
	if !sameFile(filepath.Join(procDir, "root"), "/") {
		log.Infof("Not running %s --version: postmaster %d runs in a container", exe, pm.proc.Pid)
		return append(out, notRunInContainer+"\n"...), true
	}
	f, err := os.Open(link)
	if err != nil {
		log.Infof("Cannot open the executable of postmaster %d: %s", pm.proc.Pid, err)
		return out, true
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		log.Infof("Cannot stat the executable of postmaster %d: %s", pm.proc.Pid, err)
		return out, true
	}
	if !safeToRun(fi) {
		log.Infof("Not running %s --version: it is not a regular executable file, or, as root, it is not owned by root or is writable by others", exe)
		return out, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, link, "--version")
	cmd.Args[0] = strings.TrimSuffix(exe, " (deleted)")
	cmd.WaitDelay = time.Second
	version, err := cmd.CombinedOutput()
	if err != nil {
		log.Infof("Cannot run %s --version: %s", exe, err)
		if len(version) == 0 {
			version = []byte(err.Error() + "\n")
		}
	}
	return append(out, version...), true
}

func safeToRun(fi os.FileInfo) bool {
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return false
	}
	if os.Geteuid() != 0 {
		return true
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0 && fi.Mode().Perm()&0o022 == 0
}
