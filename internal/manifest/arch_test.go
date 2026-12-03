package manifest

import "testing"

func TestForArch(t *testing.T) {
	m := New("n", nil)
	_ = m.Add(NewArchDownload("/usr/local/bin/tool", "tool", 0o755, map[string]Source{
		"amd64": {URL: "https://x/tool-amd64.tar.gz", SHA256: "aa"},
		"arm64": {URL: "https://x/tool-arm64.tar.gz", SHA256: "bb"},
	}))
	if err := m.ForArch("arm64"); err != nil {
		t.Fatal(err)
	}
	d := m.Resources[0].Download
	if d.URL != "https://x/tool-arm64.tar.gz" || d.SHA256 != "bb" || d.Arch != nil || d.Member != "tool" {
		t.Errorf("download = %+v", d)
	}
	other := New("n", nil)
	_ = other.Add(NewArchDownload("/usr/local/bin/tool", "tool", 0o755, map[string]Source{"amd64": {URL: "u"}}))
	if err := other.ForArch("riscv64"); err == nil {
		t.Error("no source for riscv64, but no error")
	}
}
