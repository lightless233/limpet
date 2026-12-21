package main

import "testing"

func TestIsTerminalReportOnly(t *testing.T) {
	reports := []string{
		"\x1b[?0u",
		"\x1b[?5u",
		"\x1b[?62;22c",
		"\x1b[>1;10;0c",
		"\x1b[?2026;2$y",
		"\x1b[7;9R",
		"\x1b[0n",
		"\x1b[4;600;800t",
		"\x1b[6;16;8t",
		"\x1b]11;rgb:1212/1414/1717\x07",
		"\x1b]10;rgb:e6e6/eaea/f0f0\x1b\\",
		"\x1b[I",
		"\x1b[O",
		"\x1bP>|ghostty\x1b\\",
		"\x1b_Gi=1;OK\x1b\\",
		"\x1b[?5u\x1b[?2026;2$y",
	}
	for _, in := range reports {
		if !isTerminalReportOnly([]byte(in)) {
			t.Errorf("isTerminalReportOnly(%q) = false, want true", in)
		}
	}

	userInputs := []string{
		"",
		"a",
		"\r",
		"\n",
		"\x1b",
		"\x1b[A",
		"\x1b[13u",
		"\x1b[97;5u",
		"\x1b[<0;10;5M",
		"\x1b[200~hello\x1b[201~",
		"\x1b[?5ua",
	}
	for _, in := range userInputs {
		if isTerminalReportOnly([]byte(in)) {
			t.Errorf("isTerminalReportOnly(%q) = true, want false", in)
		}
	}
}
