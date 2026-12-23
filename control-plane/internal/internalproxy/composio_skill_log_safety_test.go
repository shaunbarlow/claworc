package internalproxy

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"testing"
)

func TestSplitToolkitToolsSanitizesFailureLogs(t *testing.T) {
	client := fakeComposio(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream\ninjected", http.StatusInternalServerError)
	})
	var buf bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	splitToolkitTools(context.Background(), client, "toolkit\ninjected")
	got := buf.String()
	if strings.Count(got, "\n") != 2 || !strings.Contains(got, "toolkit injected") || !strings.Contains(got, "listing important tools") || !strings.Contains(got, "listing tools") {
		t.Fatalf("unsafe or unhelpful logs: %q", got)
	}
}
