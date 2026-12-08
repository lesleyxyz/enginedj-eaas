package perfdata

import (
	"bytes"
	"os"
	"testing"
)

// The testdata blobs were sent by a Denon SC LIVE 4 (Engine OS) in PutEvents
// after it analysed 30 s, 44.1 kHz click tracks served by eaas-probe.

func golden(t *testing.T, name string) []byte {
	t.Helper()
	blob, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

func TestBeatGridGolden(t *testing.T) {
	for _, tc := range []struct {
		file      string
		beatIndex int64
		offset    float64
		beats     int32
	}{
		{"sclive4-beatgrid-a.bin", -4, -88200, 64},
		{"sclive4-beatgrid-b.bin", -4, -80181.81818181816, 71},
	} {
		blob := golden(t, tc.file)
		g, err := DecodeBeatGrid(blob)
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if g.SampleRate != 44100 || g.SampleCount != 1323000 || !g.IsSet {
			t.Errorf("%s: header = %v %v %v", tc.file, g.SampleRate, g.SampleCount, g.IsSet)
		}
		if len(g.Default) != 2 || len(g.Adjusted) != 2 || len(g.Trailer) != 9 {
			t.Fatalf("%s: shape default=%d adjusted=%d trailer=%d", tc.file, len(g.Default), len(g.Adjusted), len(g.Trailer))
		}
		first := g.Default[0]
		if first.BeatIndex != tc.beatIndex || first.SampleOffset != tc.offset || first.BeatsUntilNext != tc.beats {
			t.Errorf("%s: first marker = %+v", tc.file, first)
		}
		raw, _ := Decompress(blob)
		if !bytes.Equal(g.Marshal(), raw) {
			t.Errorf("%s: re-marshal differs from the device's bytes", tc.file)
		}
		if roundTrip, err := Decompress(g.Encode()); err != nil || !bytes.Equal(roundTrip, raw) {
			t.Errorf("%s: encode round trip failed: %v", tc.file, err)
		}
	}
}

func TestOverviewWaveformGolden(t *testing.T) {
	for _, file := range []string{"sclive4-waveform.bin", "sclive4-waveform-rgb.bin"} {
		blob := golden(t, file)
		w, err := DecodeOverviewWaveform(blob)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if w.EntryCount != 1024 || w.EntryCountAgain != 1024 || w.SamplesPerEntry != 1323000.0/1024 {
			t.Errorf("%s: header = %d %d %v", file, w.EntryCount, w.EntryCountAgain, w.SamplesPerEntry)
		}
		raw, _ := Decompress(blob)
		if !bytes.Equal(w.Marshal(), raw) {
			t.Errorf("%s: re-marshal differs from the device's bytes", file)
		}
	}
	// overview_waveform's trailer is the per-band peak.
	w, _ := DecodeOverviewWaveform(golden(t, "sclive4-waveform.bin"))
	if rebuilt := NewOverviewWaveform(1323000, w.Entries); rebuilt.Trailer != w.Trailer || !bytes.Equal(rebuilt.Marshal(), w.Marshal()) {
		t.Errorf("NewOverviewWaveform trailer %v, device sent %v", rebuilt.Trailer, w.Trailer)
	}
}

func TestEmptyBlobs(t *testing.T) {
	if got := Compress(nil); !bytes.Equal(got, golden(t, "sclive4-waveform-empty.bin")) {
		t.Errorf("Compress(nil) = %x, device sends 00000000", got)
	}
	if w, err := DecodeOverviewWaveform(golden(t, "sclive4-waveform-empty.bin")); w != nil || err != nil {
		t.Errorf("empty waveform decoded to %v, %v", w, err)
	}
}

func TestConstantBeatGridMatchesDeviceShape(t *testing.T) {
	// The device's grid for the 120 BPM click track: beat 0 at sample 0.
	device, _ := DecodeBeatGrid(golden(t, "sclive4-beatgrid-a.bin"))
	built := NewConstantBeatGrid(44100, 1323000, 120, 0)
	for i, m := range built.Default {
		d := device.Default[i]
		if m.SampleOffset != d.SampleOffset || m.BeatIndex != d.BeatIndex || m.BeatsUntilNext != d.BeatsUntilNext {
			t.Errorf("marker %d: built %+v, device %+v", i, m, d)
		}
	}
}

func TestTruncatedBlobsFail(t *testing.T) {
	raw, _ := Decompress(golden(t, "sclive4-beatgrid-a.bin"))
	for _, n := range []int{0, 10, 17, 30, 60} {
		if _, err := ParseBeatGrid(raw[:n]); err == nil {
			t.Errorf("ParseBeatGrid(%d bytes) succeeded", n)
		}
	}
	if _, err := Decompress([]byte{0, 0}); err == nil {
		t.Error("Decompress accepted a 2-byte blob")
	}
}
