package app_test

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
)

// TestLiveDemo drives a real terminal: run it in one, with
// TRELLIS_UI_DEMO=1, to see the live area (and type at its prompt). Ctrl-C
// during the last step stops it as trellis does.
func TestLiveDemo(t *testing.T) {
	if os.Getenv("TRELLIS_UI_DEMO") == "" {
		t.Skip("set TRELLIS_UI_DEMO=1 and run in a terminal")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	io := app.System()
	ui := io.UI
	pause := func(d time.Duration) { time.Sleep(d) }

	fmt.Fprintln(ui.Stdout(), "Creating the development VM for example.com")
	vm := ui.Start("VM", "creating trellis-example.com (the first time takes a few minutes)")
	for _, p := range []string{"downloading the OS image (once)", "preparing its disk", "booting", "waiting for SSH"} {
		pause(250 * time.Millisecond)
		vm.Update(p)
	}
	vm.Done("trellis-example.com · Ubuntu 24.04")

	srv := ui.Start("Server", "65 changes to trellis-example.com")
	comp := ui.Start("Composer", "installing packages")
	for i := 1; i <= 20; i++ {
		srv.Update(fmt.Sprintf("writing nginx sites/example.com.conf · %d of 65", i))
		comp.Update(fmt.Sprintf("installing packages · %d of 73", i*3))
		if i == 10 {
			fmt.Fprintln(ui.Stderr(), "! a warning while two steps run")
		}
		pause(60 * time.Millisecond)
	}
	resume := ui.Pause()
	fmt.Fprint(io.ErrOut, "Password: ")
	answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	resume()
	srv.Done(fmt.Sprintf("26 packages · 46 files · answer %q", answer))
	comp.Fail("composer install failed", "Your requirements could not be resolved to an installable set of packages.", "  Problem 1")

	wide := ui.Start("Wide", "日本語のテキスト 🚀 and a very long line that a narrow terminal has to cut before its end")
	select {
	case <-ctx.Done():
	case <-time.After(1500 * time.Millisecond):
		wide.Done("done")
	}
	ui.Close()
	fmt.Fprintln(ui.Stdout(), "✓ the end")
}
