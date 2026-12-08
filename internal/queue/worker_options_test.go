package queue

import "testing"

func TestWorkerNarrationOptionBounds(t *testing.T) {
	w := &Worker{}
	w.WithNarrationMaxChars(0)
	if w.narrationMaxChars != 600 {
		t.Fatalf("非正数上限应回落到 600，得到 %d", w.narrationMaxChars)
	}
	w.WithNarrationMaxChars(900)
	if w.narrationMaxChars != 900 {
		t.Fatalf("正数上限应生效，得到 %d", w.narrationMaxChars)
	}
	w.WithNarrationCallBudget(0)
	if w.narrationCallBudget != 1 {
		t.Fatalf("非正数预算应回落到 1，得到 %d", w.narrationCallBudget)
	}
	w.WithNarrationCallBudget(3)
	if w.narrationCallBudget != 3 {
		t.Fatalf("正数预算应生效，得到 %d", w.narrationCallBudget)
	}
}
