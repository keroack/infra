//go:build windows

package cli

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// laneProcesses holds a lane's processes in a job object, which a cancellation and the lane's end
// terminate whole, every descendant included, whichever of them exited first.
type laneProcesses struct{ job windows.Handle }

func newLaneProcesses() (*laneProcesses, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE}}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	return &laneProcesses{job}, nil
}

// resumeProcess resumes every thread of a process: Go closes the handle of a child's first thread.
var resumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

// start starts child in the lane's job, which its cancellation terminates: suspended until the
// job holds it, so no descendant it starts, nor its exit, comes before.
func (p *laneProcesses) start(child *exec.Cmd) error {
	child.Cancel = func() error { return windows.TerminateJobObject(p.job, 1) }
	child.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := child.Start(); err != nil {
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME, false, uint32(child.Process.Pid))
	if err == nil {
		if err = windows.AssignProcessToJobObject(p.job, process); err == nil {
			if status, _, _ := resumeProcess.Call(uintptr(process)); status != 0 {
				err = windows.NTStatus(status)
			}
		}
		_ = windows.CloseHandle(process)
	}
	if err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
	}
	return err
}

// end terminates whatever of the lane still runs.
func (p *laneProcesses) end() {
	_ = windows.TerminateJobObject(p.job, 1)
	_ = windows.CloseHandle(p.job)
}
