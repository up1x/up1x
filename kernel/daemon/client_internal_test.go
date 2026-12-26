package daemon

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/up1x/up1x/kernel/storeloc"
)

func TestClientsThatStartAKernelAtOnceMoveALargeLogAsideOnce(t *testing.T) {
	t.Parallel()
	program := filepath.Join(t.TempDir(), "kernel")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho started\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		dir := t.TempDir()
		log := filepath.Join(dir, LogFile)
		if err := os.WriteFile(log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(log, maxLog+1); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		begin := make(chan struct{})
		for range 4 {
			wg.Go(func() {
				<-begin
				_, exited, err := start(t.Context(), &storeloc.Location{Dir: dir, Workspace: dir}, ConnectOptions{Program: program})
				if err != nil {
					t.Errorf("start: %v", err)
					return
				}
				if err := <-exited; err != nil {
					t.Errorf("the kernel: %v", err)
				}
			})
		}
		close(begin)
		wg.Wait()
		// A client that opened the log before it was moved may still have written to it.
		if old, err := os.Stat(log + ".1"); err != nil || old.Size() <= maxLog {
			t.Fatalf("the log put aside is %v, %v; want the large one", old, err)
		}
	}
}
