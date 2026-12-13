package agent

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestREQOBS016NativeStrataTimeoutIgnoresCaptureFIFO(t *testing.T) {
	const child = "MESH_TEST_STRATA_CAPTURE_FIFO"
	if os.Getenv(child) == "1" {
		checkNativeStrataTimeout(t, func(path string) error { return syscall.Mkfifo(path, 0o600) })
		return
	}

	// A blocking open on the FIFO could stall the fake clock and cleanup.
	// Use a real deadline outside the child so a regression cannot hang CI.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), child+"=1", "TMPDIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("manager did not publish its timeout with a FIFO substituted for capture: %v\n%s", ctx.Err(), out)
	}
	if err != nil {
		t.Fatalf("manager timeout fixture failed: %v\n%s", err, out)
	}
}
