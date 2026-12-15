//go:build linux

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// confined runs the command as the engine's child, in a network namespace of its own when the
// network is off. The engine adopts what the command leaves behind, as a child subreaper, so
// none of them outlives the run.
func confined(request confineRequest, stderr io.Writer) (confineOutcome, error) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return confineOutcome{}, err
	}
	defer unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0)
	// Each temporary variable names a fresh directory, writable, which the run removes.
	environment := withoutEnv(os.Environ(), "KEROACK_CONFINE_REPORT")
	for _, variable := range request.temporary {
		dir, err := os.MkdirTemp("", "confine-")
		if err != nil {
			return confineOutcome{}, err
		}
		defer os.RemoveAll(dir)
		environment = append(environment, variable+"="+dir)
		request.writable = append(request.writable, dir)
	}
	child, failure, err := confinedCommand(request)
	if err != nil {
		return confineOutcome{}, err
	}
	defer failure.Close()
	child.Env = environment
	status, err := supervise(child)
	// Nothing read, the command ran: the engine confining itself writes only why it did not become
	// it, and a command run directly has no pipe, whose nil reads nothing.
	if text, _ := io.ReadAll(failure); err == nil && len(text) > 0 {
		err = errors.New(string(text))
	}
	if err != nil {
		if request.networkOff {
			return confineOutcome{}, fmt.Errorf("the network cannot go off here: %w", withheld(err))
		}
		return confineOutcome{}, err
	}
	reapLeftovers()
	return confineOutcome{status: status, readOnly: request.readOnly, offline: request.networkOff}, nil
}

// confinedCommand is the command, or the engine itself, which confines itself and becomes the
// command: with the network off, as the first process of a user, network and mount namespace of
// their own; read-only, with each writable path created first. Root, as in a container, maps
// every id it holds, so files keep their owners and root its reach over them; a user maps only
// itself, and keeps across the engine's exec only the capabilities that raise loopback and
// mount over the Docker socket. The engine is handed the write end of a pipe, whose read end is
// returned, to say why it did not become the command. A command that is not found is so here,
// confined or not, and keeps the shell's 127.
func confinedCommand(request confineRequest) (*exec.Cmd, *os.File, error) {
	attributes := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	path, err := exec.LookPath(request.command[0])
	if err != nil {
		return nil, nil, err
	}
	if !request.networkOff && !request.readOnly {
		child := exec.Command(path, request.command[1:]...)
		child.SysProcAttr = attributes
		return child, nil, nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	inside := []string{"confine", "--inside", "--failure-fd", "3"}
	if request.networkOff {
		inside = append(inside, "--network", "off")
	}
	if request.readOnly {
		inside = append(inside, "--read-only")
		for _, path := range request.writable {
			if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				if err := os.MkdirAll(path, 0o755); err != nil {
					return nil, nil, err
				}
			}
			inside = append(inside, "--writable", path)
		}
	}
	if request.networkOff {
		attributes.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET | syscall.CLONE_NEWNS
		attributes.AmbientCaps = []uintptr{unix.CAP_NET_ADMIN, unix.CAP_SYS_ADMIN}
		if os.Geteuid() == 0 {
			if attributes.UidMappings, err = identity("/proc/self/uid_map"); err != nil {
				return nil, nil, err
			}
			if attributes.GidMappings, err = identity("/proc/self/gid_map"); err != nil {
				return nil, nil, err
			}
			attributes.GidMappingsEnableSetgroups = true
		} else {
			attributes.UidMappings = []syscall.SysProcIDMap{{ContainerID: os.Geteuid(), HostID: os.Geteuid(), Size: 1}}
			attributes.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getegid(), HostID: os.Getegid(), Size: 1}}
		}
	}
	failure, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	child := exec.Command(self, append(append(inside, "--"), request.command...)...)
	// The first extra file is the child's descriptor 3, which --failure-fd names.
	child.SysProcAttr, child.ExtraFiles = attributes, []*os.File{writer}
	return child, failure, nil
}

// identity maps each range of ids a namespace map holds onto itself.
func identity(path string) ([]syscall.SysProcIDMap, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var maps []syscall.SysProcIDMap
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s holds an unreadable line: %q", path, line)
		}
		first, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, err
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, err
		}
		maps = append(maps, syscall.SysProcIDMap{ContainerID: first, HostID: first, Size: size})
	}
	return maps, nil
}

// confineInside confines itself and becomes the command; on a failure before the exec, it
// writes why to the descriptor --failure-fd names, which it first marks to close on the exec.
func confineInside(args []string) (int, error) {
	if len(args) < 2 || args[0] != "--failure-fd" {
		return 1, confineUsage
	}
	fd, err := strconv.Atoi(args[1])
	if err != nil {
		return 1, confineUsage
	}
	unix.CloseOnExec(fd)
	_, err = os.NewFile(uintptr(fd), "failure").WriteString(becomeConfined(args[2:]).Error())
	return 1, err
}

// becomeConfined becomes the command, which keeps no capability it was handed, or says why it
// could not. With the network off, as its namespaces' first process, it raises loopback, which
// a new network namespace leaves down, and hides the Docker socket; read-only, it withholds
// every write but beneath the writable paths.
func becomeConfined(args []string) error {
	request, err := parseConfine(args)
	if err != nil {
		return err
	}
	// Landlock and no_new_privs bind the thread that sets them, which then execs the command.
	runtime.LockOSThread()
	if request.networkOff {
		if err := raiseLoopback(); err != nil {
			return fmt.Errorf("loopback stays down: %w", withheld(err))
		}
		if err := hideDocker(); err != nil {
			return fmt.Errorf("the Docker socket stays reachable: %w", withheld(err))
		}
	}
	if request.readOnly {
		if err := withholdWrites(request.writable); err != nil {
			return err
		}
	}
	// Dropping the inheritable set drops the ambient one with it.
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var capabilities [2]unix.CapUserData
	if err := unix.Capget(&header, &capabilities[0]); err != nil {
		return err
	}
	capabilities[0].Inheritable, capabilities[1].Inheritable = 0, 0
	if err := unix.Capset(&header, &capabilities[0]); err != nil {
		return err
	}
	path, err := exec.LookPath(request.command[0])
	if err != nil {
		return err
	}
	return syscall.Exec(path, request.command, os.Environ())
}

// withheld says what refused a step of the confinement's setup, by the error it returned: a
// security profile answers EACCES, as Docker's docker-default AppArmor profile does to any mount,
// and a missing capability EPERM.
func withheld(err error) error {
	switch {
	case errors.Is(err, unix.EACCES):
		return fmt.Errorf("%w: a security profile refuses it, as Docker's docker-default AppArmor profile refuses any mount; the engine's act configuration runs jobs with --security-opt apparmor=unconfined", err)
	case errors.Is(err, unix.EPERM):
		return fmt.Errorf("%w: the process lacks the capability; a container's root has it with --cap-add SYS_ADMIN, which the engine's act configuration grants, and a user has none in a user namespace of its own where the kernel restricts them (kernel.apparmor_restrict_unprivileged_userns=1)", err)
	}
	return err
}

// hideDocker binds the null device over each Docker socket the command could reach, in its own
// mount namespace: a network namespace leaves a socket's path reachable.
func hideDocker() error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}
	sockets := []string{"/var/run/docker.sock", "/run/docker.sock"}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		sockets = append(sockets, filepath.Join(dir, "docker.sock"))
	}
	if path, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok {
		sockets = append(sockets, path)
	}
	for _, socket := range sockets {
		if info, err := os.Stat(socket); err != nil || info.Mode().Type() != fs.ModeSocket {
			continue
		}
		if err := unix.Mount(os.DevNull, socket, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("%s: %w", socket, err)
		}
	}
	return nil
}

// writeRights are Landlock's rights to change a file or a directory's entries, which a
// read-only command keeps beneath its writable paths alone; truncating came with Landlock's
// ABI 3, and linking or renaming across directories with ABI 2.
const writeRights = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
	unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
	unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_REFER |
	unix.LANDLOCK_ACCESS_FS_TRUNCATE

// handledRights are the write rights a Landlock of the ABI version withholds.
func handledRights(abi int) uint64 {
	handled := uint64(writeRights)
	if abi < 3 {
		handled &^= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi < 2 {
		handled &^= unix.LANDLOCK_ACCESS_FS_REFER
	}
	return handled
}

// fileRights are the write rights a rule on a file, rather than a directory, grants.
const fileRights = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE

// withholdWrites restricts the calling thread, and what it runs, to writing beneath the
// writable paths and to the null device.
func withholdWrites(writable []string) error {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return fmt.Errorf("Landlock is unavailable here: %w", errno)
	}
	handled := handledRights(int(abi))
	attributes := unix.LandlockRulesetAttr{Handled_access_fs: handled}
	ruleset, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attributes)),
		unsafe.Sizeof(attributes), 0)
	if errno != 0 {
		return fmt.Errorf("creating the Landlock ruleset: %w", errno)
	}
	defer unix.Close(int(ruleset))
	for _, path := range append(slices.Clone(writable), os.DevNull) {
		if err := leaveWritable(int(ruleset), path, handled); err != nil {
			return fmt.Errorf("leaving %s writable: %w", path, err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, ruleset, 0, 0); errno != 0 {
		return fmt.Errorf("withholding writes: %w", errno)
	}
	return nil
}

// leaveWritable adds the rule that keeps path's handled rights, a file's own alone.
func leaveWritable(ruleset int, path string, handled uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		handled &= fileRights
	}
	rule := unix.LandlockPathBeneathAttr{Allowed_access: handled, Parent_fd: int32(fd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

func raiseLoopback() error {
	socket, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(socket)
	request, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(socket, unix.SIOCGIFFLAGS, request); err != nil {
		return err
	}
	request.SetUint16(request.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(socket, unix.SIOCSIFFLAGS, request)
}

// reapLeftovers kills and reaps every process the command left behind. The engine adopts each
// orphan, and the children of one it kills become orphans in turn.
func reapLeftovers() {
	var status unix.WaitStatus
	for {
		for _, pid := range adopted() {
			_ = unix.Kill(pid, unix.SIGKILL)
		}
		pid, err := unix.Wait4(-1, &status, unix.WNOHANG, nil)
		switch {
		case errors.Is(err, unix.ECHILD):
			return
		case pid == 0:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// adopted are the engine's children, its adopted orphans among them.
func adopted() []int {
	self := strconv.Itoa(os.Getpid())
	entries, _ := os.ReadDir("/proc")
	var children []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// The parent follows the state, after the command name, which may hold spaces and
		// parentheses.
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(fields) > 1 && fields[1] == self {
			children = append(children, pid)
		}
	}
	return children
}
