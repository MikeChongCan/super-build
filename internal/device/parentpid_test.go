package device

import (
	"os"
	"testing"
)

func TestParentPIDOfSelf(t *testing.T) {
	got, err := parentPID(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if want := os.Getppid(); got != want {
		t.Fatalf("parentPID(self) = %d, want %d", got, want)
	}
}
