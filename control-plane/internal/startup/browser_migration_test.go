package startup

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type browserAgent struct {
	calls  []string
	values []string
	fail   string
}

func (a *browserAgent) ExecOpenclaw(_ context.Context, args ...string) (string, string, int, error) {
	cmd := strings.Join(args, " ")
	a.calls = append(a.calls, cmd)
	if cmd == a.fail {
		return "", "failed", 1, nil
	}
	if cmd == "config get browser.enabled --json" {
		if len(a.values) == 0 {
			return "", "", 1, nil
		}
		v := a.values[0]
		a.values = a.values[1:]
		return v, "", 0, nil
	}
	return "", "", 0, nil
}

func TestLegacyBrowserMigration(t *testing.T) {
	tests := []struct {
		name      string
		values    []string
		fail      string
		clearErr  bool
		wantErr   bool
		wantClear bool
		wantCalls []string
	}{
		{"disabled", []string{"false", "true"}, "", false, false, true, []string{"config get browser.enabled --json", "config set browser.enabled true --json", "config get browser.enabled --json", "gateway stop --force"}},
		{"already enabled retry", []string{"true"}, "", false, false, true, []string{"config get browser.enabled --json", "gateway stop --force"}},
		{"read error", nil, "", false, true, false, []string{"config get browser.enabled --json"}},
		{"unexpected value", []string{"null"}, "", false, true, false, []string{"config get browser.enabled --json"}},
		{"set error", []string{"false"}, "config set browser.enabled true --json", false, true, false, []string{"config get browser.enabled --json", "config set browser.enabled true --json"}},
		{"verification error", []string{"false", "false"}, "", false, true, false, []string{"config get browser.enabled --json", "config set browser.enabled true --json", "config get browser.enabled --json"}},
		{"restart error", []string{"true"}, "gateway stop --force", false, true, false, []string{"config get browser.enabled --json", "gateway stop --force"}},
		{"db error", []string{"true"}, "", true, true, true, []string{"config get browser.enabled --json", "gateway stop --force"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &browserAgent{values: tt.values, fail: tt.fail}
			cleared := false
			err := reconcileLegacyBrowser(context.Background(), a, func() error {
				cleared = true
				if tt.clearErr {
					return errors.New("db failed")
				}
				return nil
			})
			if (err != nil) != tt.wantErr || cleared != tt.wantClear {
				t.Fatalf("err=%v cleared=%v", err, cleared)
			}
			if !reflect.DeepEqual(a.calls, tt.wantCalls) {
				t.Fatalf("calls=%v want=%v", a.calls, tt.wantCalls)
			}
		})
	}
}
