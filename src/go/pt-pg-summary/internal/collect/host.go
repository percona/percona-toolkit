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
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/host"
	"github.com/shirou/gopsutil/process"
	log "github.com/sirupsen/logrus"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const (
	thpPath          = "/sys/kernel/mm/transparent_hugepage/enabled"
	hostPIDNamespace = "pid:[4026531836]"
)

var hostProcessNames = map[string]bool{"postgres": true, "postmaster": true, "patroni": true, "repmgrd": true}

type hostProcess struct {
	proc    *process.Process
	ppid    int32
	cmdline []string
}

type postmaster struct {
	proc     *process.Process
	children []*process.Process
	cmdline  []string
	dataDir  string
	pidFile  []byte
	pf       *samples.PidFile
}

func collectHost(dir *samples.Dir, srv ServerInfo) (string, postmasterInfo) {
	procs, pms, patroniProcs, listed := listProcesses()
	found := sessionPostmasters(srv, pms)
	ns, err := os.Readlink("/proc/self/ns/pid")
	locality, reason := decideLocality(srv, found, listed, err == nil && ns != hostPIDNamespace)
	log.Infof("Server locality: %s (%s)", locality, reason)
	if locality != "local" {
		return locality, postmasterInfo{}
	}

	if len(found) == 0 && !listed {
		procs = &samples.Rows{Error: "cannot see the processes of other users"}
	}
	if err := dir.WriteRows("processes", procs); err != nil {
		log.Warnf("%s", err)
	}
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
			content = []byte(samples.MaskSecrets(strings.Join(samples.MaskArgs(pm.cmdline), "\n")) + "\n")
		}
		write(name, content)
	}

	var info postmasterInfo
	if len(found) == 1 {
		info = postmasterInfo{pid: int(found[0].proc.Pid), dataDir: found[0].dataDir, configFile: cmdlineConfigFile(found[0].cmdline)}
		write("executable", executable(found[0]))
	}

	collectPatroni(dir, patroniProcs, srv, info)

	if b, err := os.ReadFile(thpPath); err != nil {
		log.Infof("Cannot read %s: %s", thpPath, err)
	} else {
		write("thp", b)
	}
	return locality, info
}

func cmdlineConfigFile(args []string) string {
	if file := samples.CmdlineSetting(args, "", "config_file"); filepath.IsAbs(file) {
		return file
	}
	return ""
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
	children := map[int32][]*process.Process{}
	for _, hp := range found {
		children[hp.ppid] = append(children[hp.ppid], hp.proc)
	}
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
			pm := newPostmaster(hp.proc, hp.cmdline)
			pm.children = children[hp.proc.Pid]
			pms = append(pms, pm)
		}
	}
	_, err = (&process.Process{Pid: 1}).Ppid()
	return rows, pms, patroniProcs, err == nil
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
		b, err := readRegular(c.file)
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

func sessionPostmasters(srv ServerInfo, pms []*postmaster) []*postmaster {
	started := srv.BackendStart
	if started.IsZero() {
		started = srv.Connected
	}
	var found, same []*postmaster
	for _, pm := range pms {
		if !slices.ContainsFunc(pm.children, func(p *process.Process) bool {
			pid := int(p.Pid)
			if namespacePID(filepath.Join("/proc", strconv.Itoa(pid)), pid) != srv.BackendPID {
				return false
			}
			start, err := processStart(p)
			return err == nil && start.Sub(started).Abs() < 5*time.Second
		}) {
			continue
		}
		found = append(found, pm)
		if pm.pf != nil && pm.pf.Port == srv.Port && (srv.DataDir == "" || samePath(pm.dataDir, srv.DataDir)) {
			same = append(same, pm)
		}
	}
	if len(same) == 1 {
		return same
	}
	return found
}

func processStart(p *process.Process) (time.Time, error) {
	created, err := p.CreateTime()
	if err != nil {
		return time.Time{}, err
	}
	boot, err := host.BootTime()
	if err != nil {
		return time.Time{}, err
	}
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return time.Time{}, err
	}
	age := int64(info.Uptime) - (created/1000 - int64(boot))
	return time.Now().Add(-time.Duration(age) * time.Second), nil
}

func decideLocality(srv ServerInfo, found []*postmaster, listed, container bool) (string, string) {
	switch {
	case len(found) > 0:
		var pids []string
		for _, pm := range found {
			pids = append(pids, strconv.Itoa(int(pm.proc.Pid)))
		}
		return "local", fmt.Sprintf("backend %d of this session belongs to postmaster %s", srv.BackendPID, strings.Join(pids, " or "))
	case container:
		return "unknown", "the tool runs in a container"
	case srv.BackendPID != 0 && !srv.BackendStart.IsZero() && listed:
		return "remote", fmt.Sprintf("no local postmaster has backend %d of this session", srv.BackendPID)
	case srv.ViaSocket:
		return "local", "connected over a Unix socket"
	}
	return "unknown", "cannot see the backend of this session or the processes of other users"
}

func readRegular(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errNotRegular
	}
	return io.ReadAll(io.LimitReader(f, configMaxBytes))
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

func executable(pm *postmaster) []byte {
	procDir := filepath.Join("/proc", strconv.Itoa(int(pm.proc.Pid)))
	link := filepath.Join(procDir, "exe")
	exe, err := os.Readlink(link)
	if err != nil {
		log.Infof("Cannot read the executable of postmaster %d: %s", pm.proc.Pid, err)
		return []byte("error: " + pathError(err).Error() + "\n")
	}
	out := []byte(exe + "\n")
	if !sameFile(filepath.Join(procDir, "root"), "/") {
		log.Infof("Not running %s --version: postmaster %d runs in a container", exe, pm.proc.Pid)
		return append(out, notRunInContainer+"\n"...)
	}
	f, err := os.Open(link)
	if err != nil {
		log.Infof("Cannot open the executable of postmaster %d: %s", pm.proc.Pid, err)
		return out
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		log.Infof("Cannot stat the executable of postmaster %d: %s", pm.proc.Pid, err)
		return out
	}
	if !safeToRun(fi) {
		log.Infof("Not running %s --version: it is not a regular executable file, or, as root, it is not owned by root or is writable by others", exe)
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, fmt.Sprintf("/proc/self/fd/%d", f.Fd()), "--version")
	cmd.Args[0] = strings.TrimSuffix(exe, " (deleted)")
	cmd.WaitDelay = time.Second
	version, err := cmd.CombinedOutput()
	if err != nil {
		log.Infof("Cannot run %s --version: %s", exe, err)
		if len(version) == 0 {
			version = []byte(err.Error() + "\n")
		}
	}
	return append(out, version...)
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
