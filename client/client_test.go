package client

import "testing"

func TestDownloadPathMatchesEngineOS(t *testing.T) {
	// Observed from an SC LIVE 4 (re/evidence/captures/probe-session-01.jsonl).
	got := DownloadPath(`<C:\EAASProbe\Probe Beat 120.wav>`)
	want := "/download/%3CC%3A%5CEAASProbe%5CProbe%20Beat%20120.wav%3E"
	if got != want {
		t.Fatalf("DownloadPath = %s\nwant          %s", got, want)
	}
	if got := DownloadPath("<C:\\Müsik\\a&b_~-.flac>"); got != "/download/%3CC%3A%5CM%C3%BCsik%5Ca%26b_~-.flac%3E" {
		t.Errorf("non-ASCII / reserved characters: %s", got)
	}
}
