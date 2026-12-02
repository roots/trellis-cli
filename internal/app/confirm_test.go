package app

import (
	"errors"
	"strings"
	"testing"
)

func TestPromptsShareInput(t *testing.T) {
	s, in, _, errOut := Test()
	s.SetTTY(true)
	// Every answer is in the buffer at once, as when input is piped: each
	// prompt must read only its own line.
	in.WriteString("\nexample.org\nbad\n8.3\n2\ny\n")
	domain, err := s.Ask(Question{Prompt: "Domain", Default: "example.com"}, false)
	if err != nil || domain != "example.com" {
		t.Fatalf("domain = %q, %v", domain, err)
	}
	other, _ := s.Ask(Question{Prompt: "Other"}, false)
	php, err := s.Ask(Question{Prompt: "PHP", Default: "8.4", Check: func(a string) error {
		if a == "bad" {
			return errors.New("not a version")
		}
		return nil
	}}, false)
	if other != "example.org" || php != "8.3" || err != nil {
		t.Fatalf("other = %q, php = %q, %v", other, php, err)
	}
	if !strings.Contains(errOut.String(), "not a version") {
		t.Errorf("no error shown: %q", errOut)
	}
	i, err := s.Choose("Which key?", []string{"a", "b"}, false)
	if err != nil || i != 1 {
		t.Fatalf("choice = %d, %v", i, err)
	}
	if err := s.Confirm("OK?", false); err != nil {
		t.Fatal(err)
	}
}

func TestPromptsWithoutTerminal(t *testing.T) {
	s, _, _, _ := Test()
	if a, err := s.Ask(Question{Prompt: "PHP", Default: "8.4"}, false); a != "8.4" || err != nil {
		t.Errorf("default = %q, %v", a, err)
	}
	_, err := s.Ask(Question{Prompt: "Domain", Flag: "--domain"}, true)
	var e *Error
	if !errors.As(err, &e) || !strings.Contains(e.Hint, "--domain") {
		t.Errorf("err = %v", err)
	}
	if i, err := s.Choose("Which?", []string{"a", "b"}, false); i != 0 || err != nil {
		t.Errorf("choice = %d, %v", i, err)
	}
}

func TestAskCancelsAtEndOfInput(t *testing.T) {
	s, _, _, _ := Test()
	s.SetTTY(true)
	if _, err := s.Ask(Question{Prompt: "Domain"}, false); !errors.Is(err, ErrCancelled) {
		t.Errorf("err = %v", err)
	}
}
