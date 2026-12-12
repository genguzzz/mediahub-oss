package policy

import "testing"

// A short film is judged against bounds scaled to its runtime, not a feature's.
func TestMovieSizeScalesWithRuntime(t *testing.T) {
	p := Default()
	f := Feat("Pixar - Piper 2016.BluRay.1080p.DTS-HD.MA.7.1.HEVC-DDR", 0.54e9, 12, nil, p)
	short, why, _ := Score(f, "movie", p, 0, 6)
	feature, _, _ := Score(f, "movie", p, 0, 120)
	if short < p.MinScore {
		t.Errorf("6-minute short at 0.54 GB scored %.1f (%v), below the floor %.0f", short, why, p.MinScore)
	}
	if feature >= p.MinScore {
		t.Errorf("a 2-hour film at 0.54 GB should stay below the floor, scored %.1f", feature)
	}
}
