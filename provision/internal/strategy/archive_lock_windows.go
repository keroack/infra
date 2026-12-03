package strategy

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/keroack/infra/provision/internal/win32"
)

var archiveProcessLocks sync.Map

func acquireArchiveLock(_ *os.Root, path string) (func() error, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	canonical = strings.ToLower(canonical)
	value, _ := archiveProcessLocks.LoadOrStore(canonical, &sync.Mutex{})
	local := value.(*sync.Mutex)
	if !local.TryLock() {
		return nil, fmt.Errorf("package publication is already running")
	}
	digest := sha256.Sum256([]byte(canonical))
	mutex, err := win32.AcquireUserMutex(fmt.Sprintf("package-%x", digest), time.Millisecond)
	if err != nil {
		local.Unlock()
		return nil, err
	}
	return func() error { defer local.Unlock(); return mutex.Release() }, nil
}
