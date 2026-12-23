package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/archive"
)

func TestWriteEntries(t *testing.T) {
	all := []archive.Entry{
		{Path: "目录", IsDir: true},
		{Path: "目录/<a>\x01\"b\".txt", Size: 5, ModTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{Path: "c.txt"},
	}
	for n := range len(all) + 1 {
		w := httptest.NewRecorder()
		if err := writeEntries(w, all[:n]); err != nil {
			t.Fatal(err)
		}
		var got struct{ Entries []archive.Entry }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Entries == nil {
			t.Fatalf("%d 项：%v %s", n, err, w.Body)
		}
		if n > 0 && !reflect.DeepEqual(got.Entries, all[:n]) || len(got.Entries) != n {
			t.Fatalf("%d 项：%v", n, got.Entries)
		}
	}
}

// 排队等不到内存是暂时的，要让对方知道过一会儿再试，不能说成这个压缩包有问题。
func TestArchiveBusy(t *testing.T) {
	w := httptest.NewRecorder()
	(&Server{}).fail(w, httptest.NewRequest("GET", "/api/v1/fs/archive", nil), fmt.Errorf("读不了：%w", archive.ErrBusy))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("应该是 429：%d %s", w.Code, w.Body)
	}
}
