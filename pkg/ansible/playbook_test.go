package ansible

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestPlaybook(t *testing.T) {
	playbook := Playbook{
		Name:    "server.yml",
		Env:     "production",
		Verbose: true,
	}

	args := playbook.CmdArgs()

	expected := []string{
		"server.yml",
		"-vvvv",
		"-e",
		"env=production",
	}

	if !cmp.Equal(args, expected) {
		t.Errorf("Playbook.CmdArgs() = %v, want %v", args, expected)
	}
}

func TestPlaybookAll(t *testing.T) {
	playbook := Playbook{
		Env: "production",
	}

	playbook.SetName("server.yml")
	playbook.SetInventory("hosts/custom")
	playbook.AddArg("--tags", "users")
	playbook.AddExtraVar("site", "example.com")

	args := playbook.CmdArgs()

	expected := []string{
		"server.yml",
		"--inventory=hosts/custom",
		"--tags=users",
		"-e",
		"env=production",
		"-e",
		"site=example.com",
	}

	if !cmp.Equal(args, expected) {
		t.Errorf("Playbook.CmdArgs() = %v, want %v", args, expected)
	}
}

func TestPlaybookAddExtraVars(t *testing.T) {
	playbook := Playbook{
		Env:     "production",
		Verbose: true,
		ExtraVars: map[string]string{
			"site": "example.com",
		},
	}

	playbook.SetName("server.yml")
	playbook.AddArg("--tags", "users")
	playbook.AddExtraVars("foo=bar")

	args := playbook.CmdArgs()

	expected := []string{
		"server.yml",
		"-vvvv",
		"--tags=users",
		"-e",
		"foo=bar",
		"-e",
		"env=production",
		"-e",
		"site=example.com",
	}

	if !cmp.Equal(args, expected) {
		t.Errorf("Playbook.CmdArgs() = %v, want %v", args, expected)
	}
}

func TestPlaybookAddExtraVarsFormats(t *testing.T) {
	cases := []struct {
		name      string
		extraVars []string
		expected  []string
	}{
		{
			"key_value",
			[]string{"k=v foo=bar"},
			[]string{"dev.yml", "-e", "k=v foo=bar"},
		},
		{
			"json",
			[]string{`{"php_extensions_custom":{"php8.5-xdebug":"present"}}`},
			[]string{"dev.yml", "-e", `{"php_extensions_custom":{"php8.5-xdebug":"present"}}`},
		},
		{
			"inline_yaml",
			[]string{"{foo: bar}"},
			[]string{"dev.yml", "-e", "{foo: bar}"},
		},
		{
			"file",
			[]string{"@vars.yml"},
			[]string{"dev.yml", "-e", "@vars.yml"},
		},
		{
			"multiple",
			[]string{"a=1", `{"b":2}`, "@vars.yml"},
			[]string{"dev.yml", "-e", "a=1", "-e", `{"b":2}`, "-e", "@vars.yml"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			playbook := Playbook{Name: "dev.yml"}

			for _, extraVars := range tc.extraVars {
				playbook.AddExtraVars(extraVars)
			}

			args := playbook.CmdArgs()

			if !cmp.Equal(args, tc.expected) {
				t.Errorf("Playbook.CmdArgs() = %q, want %q", args, tc.expected)
			}
		})
	}
}
