package gateway

import (
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/receive"
	"github.com/tsienwan/lumibox/internal/transfer"
)

func TestReceivedBatches(t *testing.T) {
	old := receivedQuiet
	receivedQuiet = 100 * time.Millisecond
	defer func() { receivedQuiet = old }()
	var b receivedBatches
	got := make(chan receivedBatch, 10)
	send := func(x *receivedBatch) { got <- *x }
	a, c := &receive.Link{ID: "a"}, &receive.Link{ID: "c"}
	for range 5 {
		b.add(a, 10, send)
		time.Sleep(20 * time.Millisecond)
	}
	b.add(c, 1, send)
	sum := map[string]int{}
	for range 2 {
		x := <-got
		sum[x.link.ID] += x.n
	}
	if sum["a"] != 5 || sum["c"] != 1 {
		t.Fatalf("应该各攒成一条：%v", sum)
	}
	select {
	case x := <-got:
		t.Fatalf("多发了一条：%+v", x)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSizeText(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KB", 5 << 20: "5.0 MB", 1000 << 20: "1.0 GB", 3 << 40: "3.0 TB", 9000 << 40: "9000.0 TB"} {
		if got := sizeText(n); got != want {
			t.Errorf("%d：%s，应该是 %s", n, got, want)
		}
	}
}

func TestNumbered(t *testing.T) {
	long := ""
	for range 84 {
		long += "长"
	}
	if got := transfer.Numbered("a.jpg", 2); got != "a (2).jpg" {
		t.Error(got)
	}
	if got := transfer.Numbered(long+".j", 1); len(got) > 255 || got[len(got)-6:] != " (1).j" {
		t.Error(len(got), got)
	}
}
