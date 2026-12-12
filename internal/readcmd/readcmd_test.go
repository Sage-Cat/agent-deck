package readcmd

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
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
	a, err := Resolve(Settings{Commands: []string{"forge mr view", `forge "two words"`, "  "}, Path: []string{tools}, WriteDirs: []string{cache},
		Env: map[string]string{"ROOT": "/work", "A": "1"}}, same)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Commands) != 2 || a.Commands[0].Program != tool || a.Commands[1].Argv[1] != "two words" || a.WriteDirs[0] != cache ||
		strings.Join(a.Env, " ") != "A=1 ROOT=/work" {
		t.Errorf("access %+v", a)
	}
	if got := strings.Join(a.Names(), "|"); got != "forge mr view|forge two words" {
		t.Errorf("names %s", got)
	}
	if a, err := Resolve(Settings{Path: []string{tools}}, same); a != nil || err != nil {
		t.Errorf("no commands give %+v, %v", a, err)
	}
	ssh := []string{filepath.Dir(writeProgram(t, filepath.Join(t.TempDir(), "ssh"), "true"))}
	for _, entry := range []string{"ssh testbed", "ssh -p 2222 testbed", "ssh -p2222 -v testbed uptime", "ssh -4vp 2222 testbed", "ssh testbed -p 2222"} {
		if _, err := Resolve(Settings{Commands: []string{entry}, Path: ssh}, same); err != nil {
			t.Errorf("%s: %v", entry, err)
		}
	}
	for _, name := range []string{"PATH", "TMPDIR", "CODEX_HOME", "", "A=B"} {
		if _, err := Resolve(Settings{Commands: []string{"forge mr view"}, Path: []string{tools}, Env: map[string]string{name: "x"}}, same); err == nil {
			t.Errorf("the variable %q passes", name)
		}
	}
	for name, c := range map[string][3][]string{
		"no such program":     {{"nothere-xyz view"}, nil, nil},
		"no such directory":   {{"forge mr view"}, {filepath.Join(tools, "gone")}, nil},
		"a relative dir":      {{"forge mr view"}, {tools}, {"cache"}},
		"a file as dir":       {{"forge mr view"}, {tools}, {tool}},
		"ssh without a host":  {{"ssh"}, ssh, nil},
		"ssh with a port":     {{"ssh -p 2222"}, ssh, nil},
		"ssh with options":    {{"ssh -4v -o BatchMode=yes"}, ssh, nil},
		"ssh with no value":   {{"ssh testbed -p"}, ssh, nil},
		"ssh run by another":  {{"forge ssh testbed"}, {tools}, nil},
		"an unfinished quote": {{`forge "mr`}, {tools}, nil},
	} {
		if a, err := Resolve(Settings{Commands: c[0], Path: c[1], WriteDirs: c[2]}, same); err == nil {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestMatch(t *testing.T) {
	a := &Access{Commands: []Command{
		{Argv: []string{"forge", "mr", "view"}, Program: "/opt/forge"},
		{Argv: []string{"ssh", "testbed"}, Program: "/usr/bin/ssh"},
		{Argv: []string{"ssh", "-p", "22", "dut", "journalctl"}, Program: "/usr/bin/ssh"},
		{Argv: []string{"ssh", "ap", "-T"}, Program: "/usr/bin/ssh"},
		{Argv: []string{"ssh", "ap2", "-p", "2222"}, Program: "/usr/bin/ssh"},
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
		"ssh -p 22 dut journalctl -n 5":  "/usr/bin/ssh -p 22 dut journalctl -n 5",
		"ssh -p 22 dut uptime":           "",
		"ssh ap -T uptime -s":            "/usr/bin/ssh ap -T uptime -s",
		"ssh ap -T -oProxyCommand=x":     "",
		"ssh ap2 -p 2222 -o x":           "",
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
	tool := writeProgram(t, filepath.Join(t.TempDir(), "forge"), `echo "got $*"; echo "note" >&2; pwd; ls -A | wc -l; echo "root $ROOT"; case "$PATH" in /opt/tools:*) echo path;; esac; exit 3`)
	s, args := testSpec(t, Command{Argv: []string{"forge", "view"}, Program: tool})
	cache := t.TempDir()
	s.WriteDirs, s.Path, s.Env = []string{cache}, []string{"/opt/tools"}, []string{"ROOT=/work"}
	// What the step leaves in its directory is not where a command starts.
	if err := os.WriteFile(filepath.Join(s.Dir, "config"), []byte("[core]"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := s.Run(context.Background(), []string{"forge", "view", "$HOME;", "a b"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || !strings.Contains(res.Stdout, "got view $HOME; a b") || !strings.Contains(res.Stdout, "\n0\nroot /work\npath\n") || strings.Contains(res.Stdout, s.Dir) || res.Stderr != "note\n" || res.Problem != "" {
		t.Errorf("result %+v", res)
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{"sandbox\n", `":root"="read"`, `"/data/plan"="deny"`, `"` + cache + `"="write"`, `"` + s.Dir + `"="write"`,
		"network.enabled=true", "\n-P\n" + profileName + "\n-C\n", "\n--\n" + tool + "\n"} {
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

// slowSpec runs a command that leaves a child behind, each in a session of
// its own as the sandbox gives it; alive appears when the child outlives it.
func slowSpec(t *testing.T) (s *Spec, alive string) {
	t.Helper()
	alive = filepath.Join(t.TempDir(), "alive")
	tool := writeProgram(t, filepath.Join(t.TempDir(), "slow"), `(sleep 2; echo x > `+alive+`) & echo started; sleep 30`)
	s, _ = testSpec(t, Command{Argv: []string{"slow"}, Program: tool})
	writeProgram(t, s.Codex, `while [ "$1" != "--" ]; do shift; done
shift
setsid -w "$@"`)
	return s, alive
}

// Out of time, the command ends with everything it started.
func TestRun_StopsEverythingItStarted(t *testing.T) {
	s, alive := slowSpec(t)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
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

// The server ends, and stops its command, when its client goes away or it
// is told to stop, also while it only waits.
func TestServe_Ends(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_command","arguments":{"argv":["slow"]}}}` + "\n"
	for name, c := range map[string]struct{ running, gone, more bool }{"the client goes": {true, true, false}, "the client asks more and goes": {true, true, true},
		"a signal while running": {true, false, false}, "a signal while waiting": {false, false, false}} {
		t.Run(name, func(t *testing.T) {
			s, alive := slowSpec(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			in, client := io.Pipe()
			defer client.Close()
			done := make(chan error, 1)
			go func() { done <- Serve(ctx, s, "1", in, io.Discard) }()
			if c.running {
				if _, err := client.Write([]byte(call)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(700 * time.Millisecond)
			}
			if c.more {
				if _, err := client.Write([]byte(call + call)); err != nil {
					t.Fatal(err)
				}
			}
			if c.gone {
				client.Close()
			} else {
				stop()
			}
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the server goes on")
			}
			if c.running {
				time.Sleep(2 * time.Second)
				if _, err := os.Stat(alive); err == nil {
					t.Error("a child outlived the server")
				}
			}
		})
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
	answers, w := io.Pipe()
	requests, client := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- Serve(context.Background(), s, "1.0", requests, w)
		w.Close()
	}()
	go func() { _, _ = io.WriteString(client, in+"\n") }()
	defer time.AfterFunc(30*time.Second, func() { client.Close() }).Stop()
	var lines []string
	for sc := bufio.NewScanner(answers); len(lines) < 9 && sc.Scan(); {
		lines = append(lines, sc.Text())
	}
	client.Close()
	if err := <-served; err != nil {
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
	for _, l := range lines {
		var a answer
		if err := json.Unmarshal([]byte(l), &a); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		got = append(got, a)
	}
	if len(got) != 9 {
		t.Fatalf("%d answers: %s", len(got), lines)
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
