package proc

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/prometheus/procfs"
)

// ErrProcNotExist indicates a process couldn't be read because it doesn't exist,
// typically because it disappeared while we were reading it.
var ErrProcNotExist = fmt.Errorf("process does not exist")

// Both matching and metric collection require status.
var errReadStatus = errors.New("error reading status file")

type (
	// ID uniquely identifies a process.
	ID struct {
		// UNIX process id
		Pid int
		// The time the process started after system boot, the value is expressed
		// in clock ticks.
		StartTimeRel uint64
	}

	ThreadID ID

	// Static contains data read from /proc/pid/*
	Static struct {
		Name         string
		Cmdline      []string
		Cgroups      []string // nil if unavailable; a successful read may be empty
		ParentPid    int
		StartTime    time.Time
		EffectiveUID int
	}

	// Counts are metric counters common to threads and processes and groups.
	Counts struct {
		CPUUserTime           float64
		CPUSystemTime         float64
		ReadBytes             uint64
		WriteBytes            uint64
		MajorPageFaults       uint64
		MinorPageFaults       uint64
		CtxSwitchVoluntary    uint64
		CtxSwitchNonvoluntary uint64
	}

	// Memory describes a proc's memory usage.
	Memory struct {
		ResidentBytes         uint64
		VirtualBytes          uint64
		VmSwapBytes           uint64
		ProportionalBytes     uint64
		ProportionalSwapBytes uint64
		USSBytes              uint64
	}

	// Filedesc describes a proc's file descriptor usage and soft limit.
	Filedesc struct {
		// Open is the count of open file descriptors, -1 if unknown.
		Open int64
		// Limit is the fd soft limit for the process.
		Limit uint64
	}

	// States counts how many threads are in each state.
	States struct {
		Running  int
		Sleeping int
		Waiting  int
		Zombie   int
		Other    int
	}

	// Metrics contains data read from /proc/pid/*
	Metrics struct {
		Counts
		Memory
		Filedesc
		NumThreads uint64
		States
		Wchan string
	}

	// Thread contains per-thread data.
	Thread struct {
		ThreadID
		ThreadName string
		Counts
		Wchan string
		States
	}

	// IDInfo groups all info for a single process.
	IDInfo struct {
		ID
		Static
		Metrics
		Threads []Thread
	}

	// ProcIdInfoThreads struct {
	// 	ProcIdInfo
	// 	Threads []ProcThread
	// }

	// Proc wraps the details of the underlying procfs-reading library.
	// Any of these methods may fail if the process has disapeared.
	// We try to return as much as possible rather than an error, e.g.
	// if some /proc files are unreadable.
	Proc interface {
		// GetPid() returns the POSIX PID (process id).  They may be reused over time.
		GetPid() int
		// GetProcID() returns (pid,starttime), which can be considered a unique process id.
		GetProcID() (ID, error)
		// GetStatic() returns various details read from files under /proc/<pid>/.  Technically
		// name may not always be static.
		GetStatic() (Static, error)
		// GetMetrics() returns various metrics read from files under /proc/<pid>/.
		// It returns an error on complete failure.  Otherwise, it returns metrics
		// and 0 on complete success, 1 if some (like I/O) couldn't be read.
		GetMetrics() (Metrics, int, error)
		GetStates() (States, error)
		GetWchan() (string, error)
		GetCounts() (Counts, int, error)
		GetThreads() ([]Thread, error)
	}

	// Each procfs scan creates a fresh cache per process or task. Only
	// successful reads are shared between methods on the same handle.
	proccache struct {
		procfs.Proc
		procid  *ID
		stat    *procfs.ProcStat
		status  *procfs.ProcStatus
		cmdline []string
		cgroups []procfs.Cgroup
		io      *procfs.ProcIO
		fs      *FS
		wchan   *string
	}

	proc struct {
		proccache
	}

	// procs is a fancier []Proc that saves on some copying.
	procs interface {
		get(int) Proc
		length() int
	}

	// procfsprocs implements procs using procfs.
	procfsprocs struct {
		Procs []procfs.Proc
		fs    *FS
	}

	// Iter is an iterator over a sequence of procs. Implementations can
	// optionally provide CurrentProc() Proc to allow deferred metric reads.
	// Without it, a child awaiting its parent's group must be sampled before
	// Next, even if it ultimately inherits no group.
	Iter interface {
		// Next returns true if the iterator is not exhausted.
		Next() bool
		// Close releases any resources the iterator uses.
		Close() error
		// The iterator satisfies the Proc interface.
		Proc
	}

	// Iterators may implement CurrentProc to provide a process handle that
	// remains usable after Next and Close, for resolving child groups.
	currentProcIter interface {
		CurrentProc() Proc
	}

	// procIterator implements the Iter interface
	procIterator struct {
		// procs is the list of Proc we're iterating over.
		procs
		// idx is the current iteration, i.e. it's an index into procs.
		idx int
		// err is set with an error when Next() fails.  It is not affected by failures accessing
		// the current iteration variable, e.g. with GetProcId.
		err error
		// Proc is the current iteration variable, or nil if Next() has never been called or the
		// iterator is exhausted.
		Proc
	}

	// Source is a source of procs.
	Source interface {
		// AllProcs returns all the processes in this source at this moment in time.
		AllProcs() Iter
	}

	// FS implements Source.
	FS struct {
		procfs.FS
		BootTime    uint64
		MountPoint  string
		GatherSMaps bool
		debug       bool
	}
)

func (ii IDInfo) String() string {
	return fmt.Sprintf("%+v:%+v", ii.ID, ii.Static)
}

// Add adds c2 to the counts.
func (c *Counts) Add(c2 Delta) {
	c.CPUUserTime += c2.CPUUserTime
	c.CPUSystemTime += c2.CPUSystemTime
	c.ReadBytes += c2.ReadBytes
	c.WriteBytes += c2.WriteBytes
	c.MajorPageFaults += c2.MajorPageFaults
	c.MinorPageFaults += c2.MinorPageFaults
	c.CtxSwitchVoluntary += c2.CtxSwitchVoluntary
	c.CtxSwitchNonvoluntary += c2.CtxSwitchNonvoluntary
}

// Sub subtracts c2 from the counts.
func (c Counts) Sub(c2 Counts) Delta {
	// Reset each decreasing counter independently, without a negative delta
	// or an unsigned spike. The caller stores the new sample as the baseline.
	c.CPUUserTime = max(c.CPUUserTime, c2.CPUUserTime) - c2.CPUUserTime
	c.CPUSystemTime = max(c.CPUSystemTime, c2.CPUSystemTime) - c2.CPUSystemTime
	c.ReadBytes = max(c.ReadBytes, c2.ReadBytes) - c2.ReadBytes
	c.WriteBytes = max(c.WriteBytes, c2.WriteBytes) - c2.WriteBytes
	c.MajorPageFaults = max(c.MajorPageFaults, c2.MajorPageFaults) - c2.MajorPageFaults
	c.MinorPageFaults = max(c.MinorPageFaults, c2.MinorPageFaults) - c2.MinorPageFaults
	c.CtxSwitchVoluntary = max(c.CtxSwitchVoluntary, c2.CtxSwitchVoluntary) - c2.CtxSwitchVoluntary
	c.CtxSwitchNonvoluntary = max(c.CtxSwitchNonvoluntary, c2.CtxSwitchNonvoluntary) - c2.CtxSwitchNonvoluntary
	return Delta(c)
}

func (s *States) Add(s2 States) {
	s.Other += s2.Other
	s.Running += s2.Running
	s.Sleeping += s2.Sleeping
	s.Waiting += s2.Waiting
	s.Zombie += s2.Zombie
}

func (p IDInfo) GetThreads() ([]Thread, error) {
	return p.Threads, nil
}

// GetPid implements Proc.
func (p IDInfo) GetPid() int {
	return p.ID.Pid
}

// GetProcID implements Proc.
func (p IDInfo) GetProcID() (ID, error) {
	return p.ID, nil
}

// GetStatic implements Proc.
func (p IDInfo) GetStatic() (Static, error) {
	return p.Static, nil
}

// GetCounts implements Proc.
func (p IDInfo) GetCounts() (Counts, int, error) {
	return p.Metrics.Counts, 0, nil
}

// GetMetrics implements Proc.
func (p IDInfo) GetMetrics() (Metrics, int, error) {
	return p.Metrics, 0, nil
}

// GetStates implements Proc.
func (p IDInfo) GetStates() (States, error) {
	return p.States, nil
}

func (p IDInfo) GetWchan() (string, error) {
	return p.Wchan, nil
}

func (p *proccache) GetPid() int {
	return p.Proc.PID
}

// procfs v0.23.0 can index past the end of a truncated stat or an
// oversized Uid/Gid list in status. Isolate just those parser calls.
func readProcFile[T any](read func() (T, error)) (value T, err error) {
	defer func() {
		if cause := recover(); cause != nil {
			if _, ok := cause.(runtime.Error); !ok {
				panic(cause)
			}
			err = fmt.Errorf("%w: %v", procfs.ErrFileParse, cause)
		}
	}()
	return read()
}

func processGone(err error) bool {
	return errors.Is(err, ErrProcNotExist) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func (p *proccache) getStat() (procfs.ProcStat, error) {
	if p.stat == nil {
		stat, err := readProcFile(p.Proc.Stat)
		if err != nil {
			return procfs.ProcStat{}, err
		}
		p.stat = &stat
	}

	return *p.stat, nil
}

func (p *proccache) getStatus() (procfs.ProcStatus, error) {
	if p.status == nil {
		status, err := readProcFile(p.Proc.NewStatus)
		if err != nil {
			if processGone(err) {
				return procfs.ProcStatus{}, ErrProcNotExist
			}
			return procfs.ProcStatus{}, fmt.Errorf("%w: %w", errReadStatus, err)
		}
		p.status = &status
	}

	return *p.status, nil
}

func (p *proccache) getCgroups() ([]procfs.Cgroup, error) {
	if p.cgroups == nil {
		cgroups, err := p.Proc.Cgroups()
		if err != nil {
			return nil, err
		}
		p.cgroups = cgroups
	}

	return p.cgroups, nil
}

// GetProcID implements Proc.
func (p *proccache) GetProcID() (ID, error) {
	if p.procid == nil {
		stat, err := p.getStat()
		if err != nil {
			return ID{}, err
		}
		p.procid = &ID{Pid: p.GetPid(), StartTimeRel: stat.Starttime}
	}

	return *p.procid, nil
}

func (p *proccache) getCmdLine() ([]string, error) {
	if p.cmdline == nil {
		cmdline, err := p.Proc.CmdLine()
		if err != nil {
			return nil, err
		}
		p.cmdline = cmdline
	}
	return p.cmdline, nil
}

func (p *proccache) getWchan() (string, error) {
	if p.wchan == nil {
		wchan, err := p.Proc.Wchan()
		if err != nil {
			return "", err
		}
		p.wchan = &wchan
	}
	return *p.wchan, nil
}

func (p *proccache) getIo() (procfs.ProcIO, error) {
	if p.io == nil {
		io, err := p.Proc.IO()
		if err != nil {
			return procfs.ProcIO{}, err
		}
		p.io = &io
	}
	return *p.io, nil
}

// GetStatic returns the ProcStatic corresponding to this proc.
func (p *proccache) GetStatic() (Static, error) {
	// /proc/<pid>/cmdline is normally world-readable.
	cmdline, err := p.getCmdLine()
	if err != nil {
		return Static{}, err
	}

	// /proc/<pid>/stat is normally world-readable.
	stat, err := p.getStat()
	if err != nil {
		return Static{}, err
	}
	startTime := time.Unix(int64(p.fs.BootTime), 0).UTC()
	startTime = startTime.Add(time.Second / userHZ * time.Duration(stat.Starttime))

	// /proc/<pid>/status is normally world-readable.
	status, err := p.getStatus()
	if err != nil {
		return Static{}, err
	}

	// Cgroup data is optional; distinguish an unreadable file from an empty one.
	cgroups, err := p.getCgroups()
	var cgroupsStr []string
	if err == nil {
		cgroupsStr = make([]string, len(cgroups))
		for i, c := range cgroups {
			cgroupsStr[i] = c.Path
		}
	}

	return Static{
		Name:         stat.Comm,
		Cmdline:      cmdline,
		Cgroups:      cgroupsStr,
		ParentPid:    stat.PPID,
		StartTime:    startTime,
		EffectiveUID: int(status.UIDs[1]),
	}, nil
}

// GetCounts reads process counters and guarantees
// that stat and status are populated in the cache on success.
func (p *proc) GetCounts() (Counts, int, error) {
	return p.readCounts(true)
}

// Only context switches need per-task counters for group metrics.
// /proc/<pid>/io already includes the I/O of all threads in the process.
func (p *proc) readCounts(full bool) (Counts, int, error) {
	stat, err := p.getStat()
	if err != nil {
		if processGone(err) {
			return Counts{}, 0, ErrProcNotExist
		}
		return Counts{}, 0, fmt.Errorf("error reading stat file: %w", err)
	}

	status, err := p.getStatus()
	if err != nil {
		return Counts{}, 0, err
	}

	counts := Counts{
		CtxSwitchVoluntary:    uint64(status.VoluntaryCtxtSwitches),
		CtxSwitchNonvoluntary: uint64(status.NonVoluntaryCtxtSwitches),
	}
	if !full {
		return counts, 0, nil
	}
	counts.CPUUserTime = float64(stat.UTime) / userHZ
	counts.CPUSystemTime = float64(stat.STime) / userHZ
	counts.MajorPageFaults = uint64(stat.MajFlt)
	counts.MinorPageFaults = uint64(stat.MinFlt)
	io, err := p.getIo()
	if err != nil {
		return counts, 1, nil
	}
	counts.ReadBytes = io.ReadBytes
	counts.WriteBytes = io.WriteBytes
	return counts, 0, nil
}

func (p *proc) GetWchan() (string, error) {
	return p.getWchan()
}

func (p *proc) GetStates() (States, error) {
	stat, err := p.getStat()
	if err != nil {
		return States{}, err
	}

	var s States
	switch stat.State {
	case "R":
		s.Running++
	case "S":
		s.Sleeping++
	case "D":
		s.Waiting++
	case "Z":
		s.Zombie++
	default:
		s.Other++
	}
	return s, nil
}

// pfKthread is the kernel's PF_KTHREAD task flag (include/linux/sched.h),
// reported in the flags field of /proc/<pid>/stat.
const pfKthread = 0x00200000

// isKernelThread reports whether stat belongs to a kernel thread.
func isKernelThread(stat procfs.ProcStat) bool {
	return stat.Flags&pfKthread != 0
}

// GetMetrics reuses stat, status, io and wchan for this process handle.
func (p *proc) GetMetrics() (Metrics, int, error) {
	counts, softerrors, err := p.GetCounts()
	if err != nil {
		return Metrics{}, 0, err
	}

	// GetCounts populated both fields in this sample's cache.
	stat := *p.stat
	status := p.status
	states, _ := p.GetStates()

	numfds, err := p.Proc.FileDescriptorsLen()
	if err != nil {
		numfds = -1
		softerrors |= 1
	}

	limits, err := p.Proc.Limits()
	if err != nil {
		return Metrics{}, 0, err
	}

	wchan, err := p.GetWchan()
	if err != nil {
		softerrors |= 1
	}

	memory := Memory{
		ResidentBytes: uint64(stat.ResidentMemory()),
		VirtualBytes:  uint64(stat.VirtualMemory()),
		VmSwapBytes:   uint64(status.VmSwap),
	}

	// Kernel threads have no address space, so reading smaps_rollup always
	// fails for them (ESRCH). Skip it instead of counting a partial error.
	if p.proccache.fs.GatherSMaps && !isKernelThread(stat) {
		smaps, err := p.Proc.ProcSMapsRollup()
		if err != nil {
			softerrors |= 1
		} else {
			memory.ProportionalBytes = smaps.Pss
			memory.ProportionalSwapBytes = smaps.SwapPss
			memory.USSBytes = smaps.PrivateDirty + smaps.PrivateClean
		}
	}

	return Metrics{
		Counts: counts,
		Memory: memory,
		Filedesc: Filedesc{
			Open:  int64(numfds),
			Limit: uint64(limits.OpenFiles),
		},
		NumThreads: uint64(stat.NumThreads),
		States:     states,
		Wchan:      wchan,
	}, softerrors, nil
}

func (p *proc) GetThreads() ([]Thread, error) {
	s, err := p.readThreads(false, true)
	if len(s.threads) == 1 && s.threads[0].Pid == p.PID {
		return nil, err
	}
	return s.threads, err
}

// A temporarily ungrouped process needs counter baselines, not gauges.
func (p *proc) counterMetrics() (Metrics, int, error) {
	counts, partial, err := p.GetCounts()
	if err != nil {
		return Metrics{}, 0, err
	}
	return Metrics{Counts: counts, NumThreads: uint64(p.stat.NumThreads)}, partial, nil
}

type threadSnapshot struct {
	threads         []Thread
	missingThreadIO []bool // Indexed like threads; allocated only on failure.
	listed          bool
	partial         bool
	unreadable      map[int]bool // Listed TIDs for which we need the previous baseline.
}

func (p *proc) readThreads(countersOnly, trackThreads bool) (threadSnapshot, error) {
	tasks, err := p.fs.AllThreads(p.PID)
	if err != nil {
		return threadSnapshot{}, err
	}
	s := threadSnapshot{listed: true}
	// The leader's state is already available from the process stat.
	if len(tasks) == 1 && tasks[0].PID == p.PID {
		return s, nil
	}

	s.threads = make([]Thread, 0, len(tasks))
	for _, task := range tasks {
		t := proc{proccache{Proc: task, fs: p.fs}}
		counts, _, err := t.readCounts(trackThreads)
		if err != nil {
			if !processGone(err) {
				s.partial = true
			}
			if s.unreadable == nil {
				s.unreadable = make(map[int]bool)
			}
			s.unreadable[task.PID] = true
			continue
		}
		if trackThreads && t.io == nil {
			s.partial = true
			if s.missingThreadIO == nil {
				s.missingThreadIO = make([]bool, len(tasks))
			}
			s.missingThreadIO[len(s.threads)] = true
		}

		thread := Thread{
			ThreadID: ThreadID{Pid: task.PID, StartTimeRel: t.stat.Starttime},
			Counts:   counts,
		}
		if !countersOnly {
			if trackThreads {
				thread.ThreadName = t.stat.Comm
			}
			thread.Wchan, _ = t.GetWchan()
			thread.States, _ = t.GetStates()
		}
		s.threads = append(s.threads, thread)
	}
	if len(s.threads) == 0 {
		s.threads = nil
	}

	return s, nil
}

// See https://github.com/prometheus/procfs/blob/master/proc_stat.go for details on userHZ.
const userHZ = 100

// NewFS returns a new FS mounted under the given mountPoint. It will error
// if the mount point can't be read.
func NewFS(mountPoint string, debug bool) (*FS, error) {
	fs, err := procfs.NewFS(mountPoint)
	if err != nil {
		return nil, err
	}
	stat, err := fs.Stat()
	if err != nil {
		return nil, err
	}
	return &FS{fs, stat.BootTime, mountPoint, false, debug}, nil
}

// AllProcs implements Source.
func (fs *FS) AllProcs() Iter {
	procs, err := fs.FS.AllProcs()
	if err != nil {
		err = fmt.Errorf("Error reading procs: %v", err)
	}
	return &procIterator{procs: procfsprocs{procs, fs}, err: err, idx: -1}
}

// get implements procs.
func (p procfsprocs) get(i int) Proc {
	return &proc{proccache{Proc: p.Procs[i], fs: p.fs}}
}

// length implements procs.
func (p procfsprocs) length() int {
	return len(p.Procs)
}

func (pi *procIterator) CurrentProc() Proc { return pi.Proc }

// Next implements Iter.
func (pi *procIterator) Next() bool {
	pi.idx++
	if pi.idx < pi.procs.length() {
		pi.Proc = pi.procs.get(pi.idx)
	} else {
		pi.Proc = nil
	}
	return pi.idx < pi.procs.length()
}

// Close implements Iter.
func (pi *procIterator) Close() error {
	pi.Next()
	pi.procs = nil
	pi.Proc = nil
	return pi.err
}
