package sshproxy

import (
	"os/exec"
	"strings"
	"testing"
)

// Check the actual commands sent over SSH, including the outer su quoting.
func TestFileCommandsProtectPathOperands(t *testing.T) {
	paths := []string{"-", "-rf", "-n", "a'b \" ;$(touch injected)", " space \tand\ncontrol\x7f"}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fs := newTestFS()
			client, cleanup := newTestClient(t, fs)
			defer cleanup()
			clean := sanitizePath(path)
			quoted := shellQuote(clean)
			readPath := clean
			if readPath == "-" {
				readPath = "./-"
			}
			cases := []struct {
				name, want string
				run        func()
			}{
				{"list", "ls -la --color=never -- " + quoted, func() { _, _ = ListDirectory(client, path) }},
				{"read", "cat -- " + shellQuote(readPath), func() { _, _ = ReadFile(client, path) }},
				{"parent", "mkdir -p -- " + quoted, func() { _ = EnsureParentDir(client, path+"/file") }},
				{"mkdir", "mkdir -p -- " + quoted, func() { _ = CreateDirectory(client, path) }},
				{"delete", "rm -rf -- " + quoted, func() { _ = DeletePath(client, path) }},
				{"rename", "mv -- " + quoted + " " + quoted, func() { _ = RenamePath(client, path, path) }},
				{"copy", "cp -r -- " + quoted + " " + quoted, func() { _ = CopyPath(client, path, path) }},
				{"write", "> " + quoted, func() { _ = WriteFile(client, path, nil) }},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					fs.mu.Lock()
					fs.commands = nil
					fs.mu.Unlock()
					tc.run()
					fs.mu.Lock()
					commands := append([]string(nil), fs.commands...)
					fs.mu.Unlock()
					if len(commands) != 1 || commands[0] != suClaworc(tc.want) {
						t.Fatalf("got commands %q, want %q", commands, suClaworc(tc.want))
					}
					// Verify a real shell decodes both the outer and inner quoting without execution.
					out, err := exec.Command("sh", "-c", "printf '%s' "+shellQuote(tc.want)).Output()
					if err != nil || string(out) != tc.want {
						t.Fatalf("shell quoting: got %q, %v; want %q", out, err, tc.want)
					}
					out, err = exec.Command("sh", "-c", "printf '%s' "+quoted).Output()
					if err != nil || string(out) != clean {
						t.Fatalf("path quoting: got %q, %v; want %q", out, err, clean)
					}
				})
			}
		})
	}
}

func TestFindAmbiguousStartingPoints(t *testing.T) {
	for _, dir := range []string{"-delete", "!", "(name", "normal dir", "'quoted'"} {
		t.Run(dir, func(t *testing.T) {
			fs := newTestFS()
			client, cleanup := newTestClient(t, fs)
			defer cleanup()
			_, _ = SearchFiles(client, dir, "query")
			if strings.HasPrefix(dir, "-") || strings.HasPrefix(dir, "!") || strings.HasPrefix(dir, "(") {
				dir = "./" + dir
			}
			want := suClaworc("find " + shellQuote(dir) + " -iname '*query*' -not -path '*/\\.*' 2>/dev/null | head -200")
			fs.mu.Lock()
			defer fs.mu.Unlock()
			if len(fs.commands) != 1 || fs.commands[0] != want {
				t.Fatalf("got %q, want %q", fs.commands, want)
			}
		})
	}
}
