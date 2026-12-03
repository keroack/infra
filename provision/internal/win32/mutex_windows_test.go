//go:build windows

package win32

import (
	"runtime"
	"testing"
	"time"
)

func TestUserMutexOwnershipAndContention(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	for range 5 {
		mutex, err := AcquireUserMutex(directory, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		contender := make(chan error, 1)
		go func() {
			second, err := AcquireUserMutex(directory, 25*time.Millisecond)
			if err == nil {
				_ = second.Release()
			}
			contender <- err
		}()
		for range 20 {
			runtime.Gosched()
		}
		select {
		case err := <-contender:
			if err == nil {
				_ = mutex.Release()
				t.Fatal("contender acquired an owned mutex")
			}
		case <-time.After(5 * time.Second):
			_ = mutex.Release()
			t.Fatal("mutex contender did not finish")
		}
		if err := mutex.Release(); err != nil {
			t.Fatalf("owning thread failed to release mutex: %v", err)
		}
	}
}
