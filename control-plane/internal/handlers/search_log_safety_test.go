package handlers

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
)

func TestSearchConfigLogsSanitizeUntrustedValues(t *testing.T) {
	var buf bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	for _, tc := range []struct {
		name string
		run  func()
		want string
	}{
		{"list error", func() {
			ensureSearchPluginInstalled(context.Background(), &mockInstance{results: []callResult{{err: errors.New("bad\nerror")}}}, "bot\nforged", "brave")
		}, "bad error"},
		{"invalid list", func() {
			ensureSearchPluginInstalled(context.Background(), &mockInstance{results: []callResult{{stdout: "not json"}}}, "bot\nforged", "brave")
		}, "plugin list"},
		{"set error", func() {
			searchConfigSet(context.Background(), &mockInstance{results: []callResult{{err: errors.New("bad\nerror")}}}, "bot\nforged", "field\rforged", "path", "value")
		}, "field forged: bad error"},
		{"set stderr", func() {
			searchConfigSet(context.Background(), &mockInstance{results: []callResult{{code: 1, stderr: "bad\nerror"}}}, "bot\nforged", "field\rforged", "path", "value")
		}, "field forged failed: bad error"},
		{"unset error", func() {
			searchConfigUnset(context.Background(), &mockInstance{results: []callResult{{err: errors.New("bad\nerror")}}}, "bot\nforged", "path\rforged")
		}, "path forged: bad error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf.Reset()
			tc.run()
			got := buf.String()
			if strings.Count(got, "\n") != 1 || strings.Contains(got, "\r") || !strings.Contains(got, "bot forged") || !strings.Contains(got, tc.want) {
				t.Fatalf("unsafe or unhelpful log: %q", got)
			}
		})
	}
}
