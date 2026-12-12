package readcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeProgram(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func same(s string) string { return s }

func TestResolve(t *testing.T) {
	tools, cache := t.TempDir(), t.TempDir()
	tool := writeProgram(t, filepath.Join(tools, "forge"), "true")
	a, err := Resolve([]string{"forge mr view", `forge "two words"`, "  "}, []string{tools}, []string{cache}, same)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Commands) != 2 || a.Commands[0].Program != tool || a.Commands[1].Argv[1] != "two words" || a.WriteDirs[0] != cache {
		t.Errorf("access %+v", a)
	}
	if got := strings.Join(a.Names(), "|"); got != "forge mr view|forge two words" {
		t.Errorf("names %s", got)
	}
	if a, err := Resolve(nil, []string{tools}, nil, same); a != nil || err != nil {
		t.Errorf("no commands give %+v, %v", a, err)
	}
	for name, c := range map[string][3][]string{
		"no such program":     {{"nothere-xyz view"}, nil, nil},
		"no such directory":   {{"forge mr view"}, {filepath.Join(tools, "gone")}, nil},
		"a relative dir":      {{"forge mr view"}, {tools}, {"cache"}},
		"a file as dir":       {{"forge mr view"}, {tools}, {tool}},
		"ssh without a host":  {{"ssh"}, {filepath.Dir(writeProgram(t, filepath.Join(t.TempDir(), "ssh"), "true"))}, nil},
		"an unfinished quote": {{`forge "mr`}, {tools}, nil},
	} {
		if a, err := Resolve(c[0], c[1], c[2], same); err == nil {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestMatch(t *testing.T) {
	a := &Access{Commands: []Command{
		{Argv: []string{"forge", "mr", "view"}, Program: "/opt/forge"},
		{Argv: []string{"ssh", "testbed"}, Program: "/usr/bin/ssh"},
	}}
	for call, want := range map[string]string{
		"forge mr view 12 --json":        "/opt/forge mr view 12 --json",
		"/opt/forge mr view":             "/opt/forge mr view",
		"ssh testbed uptime":             "/usr/bin/ssh testbed uptime",
		"ssh testbed cat -n /etc/issue":  "/usr/bin/ssh testbed cat -n /etc/issue",
		"forge mr":                       "",
		"forge mr viewer":                "",
		"forge mr merge 12":              "",
		"/tmp/forge mr view":             "",
		"forge --host evil mr view":      "",
		"ssh testbed -o ProxyCommand=sh": "",
		"ssh testbed -oProxyCommand=sh":  "",
		"ssh testbed2 uptime":            "",
		"sh -c forge":                    "",
		"":                               "",
	} {
		got, err := a.Match(strings.Fields(call))
		if strings.Join(got, " ") != want || (err == nil) != (want != "") {
			t.Errorf("%q runs %q (%v), want %q", call, got, err, want)
		}
	}
	if _, err := a.Match([]string{"forge", "mr", "view", "a\x00b"}); err == nil {
		t.Error("a zero byte passes")
	}
}

// testSpec is a spec whose codex runs the command after "--" and keeps its
// own arguments in the returned file.
func testSpec(t *testing.T, commands ...Command) (*Spec, string) {
	t.Helper()
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	codex := writeProgram(t, filepath.Join(dir, "codex"), `printf '%s\n' "$@" > `+args+`
while [ "$1" != "--" ]; do shift; done
shift
exec "$@"`)
	return &Spec{Access: Access{Commands: commands}, Codex: codex, Dir: t.TempDir(), Hide: []string{"/data/plan"}, Log: filepath.Join(dir, "log")}, args
}

// A listed command runs in a sandbox with network that hides what the step
// cannot see and lets it write its temporary, cache and step directories.
func TestRun_InTheSandbox(t *testing.T) {
	tool := writeProgram(t, filepath.Join(t.TempDir(), "forge"), `echo "got $*"; echo "note" >&2; echo "$TMPDIR"; case "$PATH" in /opt/tools:*) echo path;; esac; exit 3`)
	s, args := testSpec(t, Command{Argv: []string{"forge", "view"}, Program: tool})
	cache := t.TempDir()
	s.WriteDirs, s.Path = []string{cache}, []string{"/opt/tools"}
	res, err := s.Run(context.Background(), []string{"forge", "view", "$HOME;", "a b"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || !strings.Contains(res.Stdout, "got view $HOME; a b") || !strings.Contains(res.Stdout, "\npath\n") || res.Stderr != "note\n" || res.Problem != "" {
		t.Errorf("result %+v", res)
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{"sandbox\n", `":root"="read"`, `"/data/plan"="deny"`, `"` + cache + `"="write"`, `"` + s.Dir + `"="write"`,
		"network.enabled=true", "\n-P\n" + profileName + "\n-C\n" + s.Dir + "\n--\n" + tool + "\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("codex got no %q in:\n%s", want, got)
		}
	}
	log, err := os.ReadFile(s.Log)
	if err != nil || !strings.Contains(string(log), `"exit":3`) || strings.Contains(string(log), "got view") {
		t.Errorf("log %s (%v)", log, err)
	}
}

func TestRun_Refuses(t *testing.T) {
	s, args := testSpec(t, Command{Argv: []string{"forge", "view"}, Program: "/opt/forge"})
	if _, err := s.Run(context.Background(), []string{"forge", "merge"}); err == nil || !strings.Contains(err.Error(), "forge view") {
		t.Errorf("error %v", err)
	}
	if _, err := os.Stat(args); err == nil {
		t.Error("a refused call reached codex")
	}
	if log, _ := os.ReadFile(s.Log); !strings.Contains(string(log), "refused") {
		t.Errorf("log %s", log)
	}
}

func TestRun_CutsLongOutput(t *testing.T) {
	tool := writeProgram(t, filepath.Join(t.TempDir(), "long"), `head -c 400000 /dev/zero | tr '\0' x`)
	s, _ := testSpec(t, Command{Argv: []string{"long"}, Program: tool})
	res, err := s.Run(context.Background(), []string{"long"})
	if err != nil || len(res.Stdout) > maxOutput+200 || !strings.Contains(res.Stdout, "of 400000 bytes shown") {
		t.Errorf("%d bytes, %v", len(res.Stdout), err)
	}
}

// When the caller ends, the command and its children end with it.
func TestRun_StopsTheWholeGroup(t *testing.T) {
	alive := filepath.Join(t.TempDir(), "alive")
	tool := writeProgram(t, filepath.Join(t.TempDir(), "slow"), `(sleep 2; echo x > `+alive+`) & echo started; sleep 30`)
	s, _ := testSpec(t, Command{Argv: []string{"slow"}, Program: tool})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	res, err := s.Run(ctx, []string{"slow"})
	if err != nil || res.ExitCode != -1 || !strings.Contains(res.Problem, "stopped after") || !strings.Contains(res.Stdout, "started") {
		t.Errorf("result %+v, %v", res, err)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(alive); err == nil {
		t.Error("a child outlived the command")
	}
}

func TestServe(t *testing.T) {
	tool := writeProgram(t, filepath.Join(t.TempDir(), "forge"), `echo "out $2"; [ "$2" != bad ]`)
	s, _ := testSpec(t, Command{Argv: []string{"forge", "view"}, Program: tool})
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_command","arguments":{"argv":["forge","view","12"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_command","arguments":{"argv":["forge","view","bad"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_command","arguments":{"argv":["rm","-rf","/"]}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"other","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":"s","method":"ping"}`,
		`{"jsonrpc":"2.0","id":7,"method":"resources/list"}`,
		`not json`,
	}, "\n")
	var out bytes.Buffer
	if err := Serve(context.Background(), s, "1.0", strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		ID     any `json:"id"`
		Result struct {
			ServerInfo map[string]string `json:"serverInfo"`
			Tools      []struct{ Name, Description string }
			IsError    bool                    `json:"isError"`
			Content    []struct{ Text string } `json:"content"`
		} `json:"result"`
		Error *struct{ Code int } `json:"error"`
	}
	var got []answer
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var a answer
		if err := json.Unmarshal([]byte(l), &a); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		got = append(got, a)
	}
	if len(got) != 9 {
		t.Fatalf("%d answers: %s", len(got), out.String())
	}
	if got[0].Result.ServerInfo["version"] != "1.0" || len(got[1].Result.Tools) != 1 || !strings.Contains(got[1].Result.Tools[0].Description, "forge view") {
		t.Errorf("handshake %+v", got[:2])
	}
	if r := got[2].Result; r.IsError || r.Content[0].Text != "out 12\n" || r.Content[1].Text != "[exit status 0]" {
		t.Errorf("call %+v", r)
	}
	if r := got[3].Result; !r.IsError || r.Content[1].Text != "[exit status 1]" {
		t.Errorf("failed call %+v", r)
	}
	if r := got[4].Result; !r.IsError || !strings.Contains(r.Content[0].Text, "not a listed read command") {
		t.Errorf("refused call %+v", r)
	}
	for i, code := range map[int]int{5: -32602, 7: -32601, 8: -32700} {
		if got[i].Error == nil || got[i].Error.Code != code {
			t.Errorf("answer %d: %+v, want error %d", i, got[i], code)
		}
	}
	if got[6].ID != "s" || got[6].Error != nil {
		t.Errorf("ping %+v", got[6])
	}
}
