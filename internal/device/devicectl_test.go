package device

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/model"
)

func TestConsoleConfirmationStoredWhenLaunchTimerFires(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	xcrunScript := `#!/bin/sh
printf '%s\n' "Launched application with com.example.mobile bundle identifier. The process identifier is 5151."
sleep 30
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "xcrun"), []byte(xcrunScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+":/usr/bin:/bin")

	timerC := make(chan time.Time, 1)
	origTimer := newLaunchTimer
	newLaunchTimer = func(time.Duration) (<-chan time.Time, func() bool) {
		return timerC, func() bool { return false }
	}
	observed := make(chan struct{})
	origHook := afterLaunchLineStored
	origObserved := launchTimerObserved
	afterLaunchLineStored = func() {
		timerC <- time.Now()
		<-observed
	}
	launchTimerObserved = observed
	t.Cleanup(func() {
		newLaunchTimer = origTimer
		afterLaunchLineStored = origHook
		launchTimerObserved = origObserved
	})

	_, pid, err := launchDevicectlWithConsole(
		context.Background(),
		"com.example.mobile",
		[]string{"devicectl", "device", "process", "launch", "--console", "com.example.mobile"},
		os.Environ(),
		filepath.Join(tmp, "missing-launch.json"),
		time.Hour,
		50*time.Millisecond,
		"",
	)
	if err != nil {
		var exitCoder interface{ ExitCode() int }
		if errors.As(err, &exitCoder) && exitCoder.ExitCode() == model.ExitTimeout {
			t.Fatalf("launch timer treated a stored confirmation as a timeout: %v", err)
		}
		t.Fatalf("launchDevicectlWithConsole: %v", err)
	}
	if pid != 5151 {
		t.Fatalf("confirmed pid = %d, want 5151", pid)
	}
}
