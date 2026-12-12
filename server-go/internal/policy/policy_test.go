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

// A Dolby Vision release with no HDR10 layer named (profile 5) plays green in browsers: it scores below the
// same release with an HDR10 layer.
func TestDolbyVisionOnlyRanksLower(t *testing.T) {
	p := Default()
	only := Feat("Iron.Fist.Education.S01E03.2160p.NF.WEB-DL.DDP5.1.Atmos.DV.H.265-GRP", 6e9, 20, []int{3}, p)
	both := Feat("Iron.Fist.Education.S01E03.2160p.NF.WEB-DL.DDP5.1.Atmos.DV.HDR10.H.265-GRP", 6e9, 20, []int{3}, p)
	if !only.DVOnly || both.DVOnly {
		t.Fatalf("DVOnly: DV-only %v, DV+HDR10 %v", only.DVOnly, both.DVOnly)
	}
	a, _, _ := Score(only, "tv", p, 1, 60)
	b, _, _ := Score(both, "tv", p, 1, 60)
	if a >= b-20 {
		t.Errorf("DV-only %.1f should rank well below DV+HDR10 %.1f", a, b)
	}
}
