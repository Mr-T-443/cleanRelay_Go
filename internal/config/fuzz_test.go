package config

import "testing"

func FuzzParseINI(f *testing.F) {
	f.Add(DefaultConfigINITemplate)
	f.Add("[server]\nport = 9494 # comment\n[ssh.box]\nhost = 10.0.0.1\n")
	f.Add("[unclosed\nkey = \"val\\nline\"\n")
	f.Fuzz(func(_ *testing.T, data string) {
		_, _ = parseINI(data)
	})
}

func FuzzResolvePathJail(f *testing.F) {
	f.Add("../etc/passwd")
	f.Add("sub/../../escape")
	f.Add("./ok/file.txt")
	f.Add("/tmp/abs")
	home := f.TempDir()
	proj := f.TempDir()
	jail := true
	st, err := Load(LoadOptions{DataDir: home, ProjectDir: proj, TokenOverride: "tok", FolderJail: &jail})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, cand string) {
		res, out, err := st.ResolvePath(cand)
		if err == nil && (out || !isWithinRoot(st.ProjectRoot(), res)) {
			t.Fatalf("jail escape: %q -> %q", cand, res)
		}
	})
}
