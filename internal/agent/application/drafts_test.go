package application

import (
	"strings"
	"testing"
)

func TestDraftIsolationAndCleanup(t *testing.T) {
	var d Drafts
	write, closeOld := d.begin(11, "a", 7, 3)
	write("你好\nNAG")
	if len(d.Snapshot(11, "b"))+len(d.Snapshot(12, "a")) != 0 || d.Snapshot(11, "a")[0].Text != "你好\n" {
		t.Fatal("partial control or wrong conversation")
	}
	write("I_FOCUS_key")
	write("private")
	if d.Snapshot(11, "a")[0].Text != "你好\n" {
		t.Fatal("control footer exposed")
	}
	next, stop := d.begin(11, "a", 7, 3)
	closeOld()
	write("late")
	next("第二轮")
	if d.Snapshot(11, "a")[0].Text != "第二轮" {
		t.Fatal("stale attempt changed retry")
	}
	stop()
	if len(d.Snapshot(11, "a")) != 0 {
		t.Fatal("finished draft retained")
	}
	write, _ = d.begin(11, "a", 9, 4)
	write(strings.Repeat("x", 32769))
	if len(d.Snapshot(11, "a")) != 0 {
		t.Fatal("oversized draft retained")
	}
}
