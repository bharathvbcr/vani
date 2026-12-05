//go:build windows

package agentcli

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
)

// On Windows the CLI's process tree is a job object: started puts the CLI in a
// new job, and cancelling the run terminates every process in it, so a helper
// the CLI started cannot hold the pipes open or run on after the timeout.
//
// The CLI joins the job just after it starts, not at creation (os/exec cannot
// create a process inside a job). A child it starts in that window is outside
// the job, and a cancel kills only the CLI and what joined after. The CLIs run
// here start their helpers after their own start-up, well past that window.
//
// The job does not kill on close: as with the Unix process group, a helper
// still running after the CLI exits on its own is left alone. Only a cancelled
// run kills the tree.

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW   = kernel32.NewProc("CreateJobObjectW")
	procAssignProcessToJob = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject = kernel32.NewProc("TerminateJobObject")
)

// processSetQuota is PROCESS_SET_QUOTA, which AssignProcessToJobObject needs
// on the process handle together with PROCESS_TERMINATE.
const processSetQuota = 0x0100

// jobGroup is the CLI's job. job is 0 until started has put the CLI in one.
type jobGroup struct {
	cmd *exec.Cmd
	mu  sync.Mutex
	job syscall.Handle
}

// ownGroup makes cancelling cmd terminate its job. Call it before cmd.Start,
// and started right after.
func ownGroup(cmd *exec.Cmd) *jobGroup {
	g := &jobGroup{cmd: cmd}
	cmd.Cancel = g.kill
	return g
}

// kill terminates the job, or the CLI alone when it never joined one.
func (g *jobGroup) kill() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		r, _, terr := procTerminateJobObject.Call(uintptr(g.job), 1)
		if r != 0 {
			return nil
		}
		if err := g.cmd.Process.Kill(); err != nil {
			return fmt.Errorf("agentcli: terminate job: %w; kill: %w", terr, err)
		}
		return nil
	}
	return g.cmd.Process.Kill()
}

// started puts the started CLI in a new job object. A CLI that has already
// exited needs none. Any other error means the tree cannot be bounded: the
// caller kills the CLI and reports the run as failed.
func (g *jobGroup) started() error {
	for _, p := range []*syscall.LazyProc{procCreateJobObjectW, procAssignProcessToJob, procTerminateJobObject} {
		if err := p.Find(); err != nil {
			return fmt.Errorf("agentcli: job objects: %w", err)
		}
	}
	proc, err := syscall.OpenProcess(processSetQuota|syscall.PROCESS_TERMINATE|syscall.SYNCHRONIZE, false, uint32(g.cmd.Process.Pid))
	if err != nil {
		return fmt.Errorf("agentcli: open the CLI process: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(proc) }()
	r, _, err := procCreateJobObjectW.Call(0, 0)
	if r == 0 {
		return fmt.Errorf("agentcli: create job object: %w", err)
	}
	job := syscall.Handle(r)
	if r, _, err := procAssignProcessToJob.Call(uintptr(job), uintptr(proc)); r == 0 {
		_ = syscall.CloseHandle(job)
		if ev, werr := syscall.WaitForSingleObject(proc, 0); werr == nil && ev == syscall.WAIT_OBJECT_0 {
			return nil // it already exited: no tree is left to bound
		}
		return fmt.Errorf("agentcli: put the CLI in a job object: %w", err)
	}
	g.mu.Lock()
	g.job = job
	g.mu.Unlock()
	return nil
}

// close lets the job handle go once the run has been waited for. Closing kills
// nothing: the job was not made to kill on close.
func (g *jobGroup) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job != 0 {
		_ = syscall.CloseHandle(g.job)
		g.job = 0
	}
}
