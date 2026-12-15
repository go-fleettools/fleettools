package main

import "testing"

func TestDecodeItemsRefusesAnAnswerOverTheBound(t *testing.T) {
	old := maxForge
	maxForge = 8
	defer func() { maxForge = old }()
	if _, err := decodeItems([]byte(`[{"number":1,"title":"t"}]`), "o/r", "comment"); err == nil {
		t.Error("an answer over the bound was decoded")
	}
	maxForge = 26 // exactly the length of the input below
	if got, err := decodeItems([]byte(`[{"number":1,"title":"t"}]`), "o/r", "comment"); err != nil || len(got) != 2 {
		t.Errorf("an answer at the bound: %v, %v", got, err)
	}
}
