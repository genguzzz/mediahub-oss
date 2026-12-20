package subsearch

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// Speech bursts in the audio 2.5 s after the subtitle's lines: the offset is +2.5 and shifting fixes it.
func TestAlign(t *testing.T) {
	const secs = 120
	pcm := make([]int16, secs*8000)
	var ass strings.Builder
	ass.WriteString("[Events]\nDialogue: 0,0:00:00.00,0:00:59.00,OP,,0,0,0,,op song\n")
	for k := 0; k < 30; k++ {
		start := 2.0 + float64(k)*3.7
		end := start + 1.0 + float64(k%3)*0.4
		fmt.Fprintf(&ass, "Dialogue: 0,0:%02d:%05.2f,0:%02d:%05.2f,Default,,0,0,0,,line %d\n", int(start)/60, math.Mod(start, 60), int(end)/60, math.Mod(end, 60), k)
		for i := int((start + 2.5) * 8000); i < int((end+2.5)*8000) && i < len(pcm); i++ {
			pcm[i] = int16(8000 * math.Sin(float64(i)/3))
		}
	}
	for i := range pcm { // background noise
		pcm[i] += int16(i*7919%97) - 48
	}
	off := BestOffset(SpeechActivity(pcm), ass.String())
	if off == nil || math.Abs(*off-2.5) > 0.11 {
		t.Fatalf("offset: %v", off)
	}
	shifted := string(ShiftASS([]byte(ass.String()), *off))
	if !strings.HasPrefix(shifted, "\ufeff[Events]") || !strings.Contains(shifted, "Dialogue: 0,0:00:04.50,0:00:05.50,Default") {
		t.Errorf("shifted: %q", shifted[:200])
	}
	if again := BestOffset(SpeechActivity(pcm), shifted); again == nil || math.Abs(*again) > 0.11 {
		t.Errorf("after shift: %v", again)
	}
	if BestOffset(SpeechActivity(pcm[:30*8000]), ass.String()) != nil {
		t.Error("under a minute of audio should give no offset")
	}
	if BestOffset(SpeechActivity(pcm), "[Events]\n") != nil {
		t.Error("no dialogue should give no offset")
	}
	if got := string(ShiftASS([]byte("Dialogue: 0,0:00:01.00,0:00:02.00,x\n"), -5)); got != "\ufeffDialogue: 0,0:00:00.00,0:00:00.00,x\n" {
		t.Errorf("clamp: %q", got)
	}
}
