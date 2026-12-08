package main

import (
	"encoding/binary"
	"math"

	"enginedj-eaas/library"
)

const sampleRate = 44100

// keyRoots gives, per Engine key index (0 = C major/8B, 1 = A minor/8A, ...),
// the root's semitone above C.
var keyRoots = [24]int{0, 9, 7, 4, 2, 11, 9, 6, 4, 1, 11, 8, 6, 3, 1, 10, 8, 5, 3, 0, 10, 7, 5, 2}

// grooveWAV renders a simple four-on-the-floor groove: kick on every beat,
// claps on 2 and 4, off-beat hats and bass, and a sustained triad in key, so
// that a player's own analysis finds the tempo and key the track claims.
func grooveWAV(bpm float64, key library.Key, seconds int, seed uint64) []byte {
	n := seconds * sampleRate
	out := make([]float64, n)
	spb := 60 / bpm * sampleRate // samples per beat
	semi := 0
	minor := false
	if key >= 0 && int(key) < len(keyRoots) {
		semi, minor = keyRoots[key], key%2 == 1
	}
	root := 65.406 * math.Pow(2, float64(semi)/12) // octave 2
	third := 4.0
	if minor {
		third = 3
	}
	chord := []float64{root * 2, root * 2 * math.Pow(2, third/12), root * 2 * math.Pow(2, 7.0/12), root * 4}
	rng := seed | 1
	noise := func() float64 {
		rng ^= rng << 13
		rng ^= rng >> 7
		rng ^= rng << 17
		return float64(int64(rng>>11)%2000)/1000 - 1
	}
	kickPhase, bassPhase := 0.0, 0.0
	for i := range out {
		pos := float64(i) / spb // position in beats
		beat := math.Floor(pos)
		inBeat := (pos - beat) * spb / sampleRate // seconds since the beat
		v := 0.0
		// Kick: short pitch drop 165 -> 45 Hz with a click on the attack,
		// the clearest possible onset on every beat.
		if inBeat < 1.0/sampleRate {
			kickPhase = 0
		}
		kickPhase += 2 * math.Pi * (45 + 120*math.Exp(-inBeat/0.025)) / sampleRate
		v += math.Sin(kickPhase) * math.Exp(-inBeat/0.11)
		v += 0.35 * noise() * math.Exp(-inBeat/0.003)
		// Clap on beats 2 and 4, short.
		if int(beat)%2 == 1 {
			v += 0.06 * noise() * math.Exp(-inBeat/0.03)
		}
		// Closed hat on the off-beat (high, short: no low-frequency onset).
		if half := pos - beat - 0.5; half >= 0 {
			v += 0.1 * (noise() - 0.5*noise()) * math.Exp(-half*spb/sampleRate/0.01)
		}
		// Sustained bass on the root, ducked under the kick (sidechain feel)
		// instead of separate off-beat notes.
		bassPhase += 2 * math.Pi * root / sampleRate
		duck := 1 - math.Exp(-inBeat/0.09)
		v += 0.16 * duck * math.Sin(bassPhase)
		// Sustained chord with a slow swell, gives the key away.
		swell := 0.6 + 0.4*math.Sin(2*math.Pi*float64(i)/(spb*16))
		t := float64(i) / sampleRate
		for _, cf := range chord {
			v += 0.045 * swell * math.Sin(2*math.Pi*cf*t)
		}
		out[i] = v
	}
	fade(out, sampleRate/20)
	return wav(out)
}

// toneWAV renders a sine tone.
func toneWAV(hz float64, seconds int) []byte {
	out := make([]float64, seconds*sampleRate)
	for i := range out {
		out[i] = 0.5 * math.Sin(2*math.Pi*hz*float64(i)/sampleRate)
	}
	fade(out, sampleRate/20)
	return wav(out)
}

func fade(s []float64, n int) {
	n = min(n, len(s)/2)
	for i := 0; i < n; i++ {
		g := float64(i) / float64(n)
		s[i] *= g
		s[len(s)-1-i] *= g
	}
}

// wav encodes 16-bit 44.1 kHz stereo PCM (both channels equal),
// normalised to -1 dBFS.
func wav(s []float64) []byte {
	peak := 1e-9
	for _, v := range s {
		peak = max(peak, math.Abs(v))
	}
	gain := 0.89 / peak
	data := len(s) * 4
	b := make([]byte, 44, 44+data)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+data))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:], 2) // stereo
	binary.LittleEndian.PutUint32(b[24:], sampleRate)
	binary.LittleEndian.PutUint32(b[28:], sampleRate*4)
	binary.LittleEndian.PutUint16(b[32:], 4)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(data))
	for _, v := range s {
		x := uint16(int16(math.Round(v * gain * 32767)))
		b = binary.LittleEndian.AppendUint16(b, x)
		b = binary.LittleEndian.AppendUint16(b, x)
	}
	return b
}
