package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/cli"
	"github.com/roots/trellis-cli/trellis"
)

func TestXdebugTunnelOpenRunValidations(t *testing.T) {
	defer trellis.LoadFixtureProject(t)()

	if err := os.WriteFile("xdebug-tunnel.yml", nil, 0644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name            string
		projectDetected bool
		args            []string
		out             string
		code            int
	}{
		{
			"no_project",
			false,
			nil,
			"No Trellis project detected",
			1,
		},
		{
			"no_args",
			true,
			nil,
			"Error: missing arguments (expected exactly 1, got 0)",
			1,
		},
		{
			"too_many_args",
			true,
			[]string{"1.2.3.4", "foo"},
			"Error: too many arguments",
			1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := cli.NewMockUi()
			trellis := trellis.NewMockTrellis(tc.projectDetected)
			tunnelOpenCommand := NewXdebugTunnelOpenCommand(ui, trellis)

			code := tunnelOpenCommand.Run(tc.args)

			if code != tc.code {
				t.Errorf("expected code %d to be %d", code, tc.code)
			}

			combined := ui.OutputWriter.String() + ui.ErrorWriter.String()

			if !strings.Contains(combined, tc.out) {
				t.Errorf("expected output %q to contain %q", combined, tc.out)
			}
		})
	}
}

func TestXdebugTunnelOpenRun(t *testing.T) {
	defer trellis.LoadFixtureProject(t)()

	if err := os.WriteFile("xdebug-tunnel.yml", nil, 0644); err != nil {
		t.Fatal(err)
	}
	trellis := trellis.NewTrellis()

	cases := []struct {
		name string
		args []string
		out  string
		code int
	}{
		{
			"default",
			[]string{"1.2.3.4"},
			"ansible-playbook xdebug-tunnel.yml -e sshd_allow_tcp_forwarding=yes -e xdebug_remote_enable=1 -e xdebug_tunnel_inventory_host=1.2.3.4",
			0,
		},
		{
			"with_verbose",
			[]string{"--verbose", "1.2.3.4"},
			"ansible-playbook xdebug-tunnel.yml -vvvv -e sshd_allow_tcp_forwarding=yes -e xdebug_remote_enable=1 -e xdebug_tunnel_inventory_host=1.2.3.4",
			0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := cli.NewMockUi()
			defer MockUiExec(t, ui)()

			tunnelOpenCommand := NewXdebugTunnelOpenCommand(ui, trellis)

			code := tunnelOpenCommand.Run(tc.args)

			if code != tc.code {
				t.Errorf("expected code %d to be %d", code, tc.code)
			}

			combined := ui.OutputWriter.String() + ui.ErrorWriter.String()

			if !strings.Contains(combined, tc.out) {
				t.Errorf("expected output %q to contain %q", combined, tc.out)
			}
		})
	}
}

func TestXdebugTunnelOpenRunMissingPlaybook(t *testing.T) {
	for _, args := range [][]string{nil, {"1.2.3.4"}} {
		t.Run("args:"+strings.Join(args, ","), func(t *testing.T) {
			defer trellis.LoadFixtureProject(t)()
			trellis := trellis.NewTrellis()

			ui := cli.NewMockUi()
			defer MockUiExec(t, ui)()

			code := NewXdebugTunnelOpenCommand(ui, trellis).Run(args)

			if code != 1 {
				t.Errorf("expected code %d to be 1", code)
			}

			combined := ui.OutputWriter.String() + ui.ErrorWriter.String()

			for _, out := range []string{"DEPRECATED: 'trellis xdebug-tunnel' is deprecated", "xdebug-tunnel.yml not found"} {
				if !strings.Contains(combined, out) {
					t.Errorf("expected output %q to contain %q", combined, out)
				}
			}

			for _, out := range []string{"ansible-playbook", "missing arguments"} {
				if strings.Contains(combined, out) {
					t.Errorf("expected output %q not to contain %q", combined, out)
				}
			}
		})
	}
}
