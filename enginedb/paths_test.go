package enginedb

import "testing"

func TestMediaPath(t *testing.T) {
	const root = "C:/Users/Lesle/Music/Engine Library"
	for _, tc := range []struct{ db, want string }{
		// Report 17 §3.1 and live run 2.
		{"EAASTest/Probe Beat 120.wav", root + "/EAASTest/Probe Beat 120.wav"},
		{`EAASSynth\backslash.wav`, root + "/EAASSynth/backslash.wav"},
		{"./EAASSynth/../EAASSynth/dot.wav", root + "/EAASSynth/dot.wav"},
		{"EAASSynth//double.wav", root + "/EAASSynth/double.wav"},
		{"../../Downloads/tidal/x.m4a", "C:/Users/Lesle/Downloads/tidal/x.m4a"},
		{"d:/Music/x.mp3", "D:/Music/x.mp3"},
		{"/Music/x.mp3", root + "/Music/x.mp3"},
		{"../../../../../x.mp3", "C:/../x.mp3"},
		{"", root},
		{root + "/EAASSynth/absolute.wav", root + "/EAASSynth/absolute.wav"},
		// Any [A-Za-z][A-Za-z0-9$]*: is a root name (report 17), so the
		// streaming:// paths of Engine DJ 5.4.0 (report 26) are absolute.
		{"streaming://Beatport%20LINK/Track/12345", "Streaming:/Beatport%20LINK/Track/12345"},
		{"vol$2:/Music/x.mp3", "Vol$2:/Music/x.mp3"},
		{"vol-2:/Music/x.mp3", root + "/vol-2:/Music/x.mp3"},
		{"ab:x.mp3", root + "/ab:x.mp3"}, // root name without root directory: relative
		{"net://NAS/Music/./x.mp3", "net://NAS/Music/x.mp3"},
	} {
		if got := mediaPath(root, tc.db); got != tc.want {
			t.Errorf("mediaPath(%q) = %q, want %q", tc.db, got, tc.want)
		}
	}
	if got := mediaPath("c:/Lib", "a.wav"); got != "C:/Lib/a.wav" {
		t.Errorf("drive letter: %q", got)
	}
}

func TestRelativeToRoot(t *testing.T) {
	const root = "C:/Users/Lesle/Music/Engine Library"
	for _, tc := range []struct {
		request, rel string
		ok           bool
	}{
		{root + "/EAASSynth/t1.wav", "EAASSynth/t1.wav", true},
		{`C:\Users\Lesle\Music\Engine Library\EAASSynth\t1.wav`, "EAASSynth/t1.wav", true},
		{"c:/Users/Lesle/Music/Engine Library/EAASSynth/t1.wav", "EAASSynth/t1.wav", true}, // drive letter only
		{"c:/users/lesle/music/engine library/eaassynth/t1.wav", "../../../../users/lesle/music/engine library/eaassynth/t1.wav", true},
		{root + "/EAASSynth/../EAASSynth/t1.wav", "EAASSynth/../EAASSynth/t1.wav", true}, // not normalised
		{"C:/Users/Lesle/Downloads/x.mp3", "../../Downloads/x.mp3", true},
		{"D:/Music/x.mp3", "", false}, // another volume
		{"", "", false},
		{"<" + root + "/t1.wav>", "", false},
		{"relative/t1.wav", "", false},
		{root + "/\xff.wav", "", false},
		{"streaming://Beatport%20LINK/Track/12345", "", false},
		{"Streaming:/Beatport%20LINK/Track/12345", "", false},
		{"net://NAS/Music/x.mp3", "", false},
	} {
		rel, ok := relativeToRoot(root, tc.request)
		if rel != tc.rel || ok != tc.ok {
			t.Errorf("relativeToRoot(%q) = %q, %v; want %q, %v", tc.request, rel, ok, tc.rel, tc.ok)
		}
	}
}
