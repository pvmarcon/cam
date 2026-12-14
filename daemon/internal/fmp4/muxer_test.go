package fmp4

import (
	"encoding/hex"
	"testing"
)

func TestSplitAnnexBAndMuxer(t *testing.T) {
	// Real SPS + PPS + truncated IDR sample captured from FH8616 V360 Pro camera.
	sampleHex := "00000001674d001f8d8d402802dd37010101400002ee000057e401" +
		"0000000168ee3880" +
		"000000016588800004c000009752096925868830"
	raw, err := hex.DecodeString(sampleHex)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}

	nalus := SplitAnnexB(raw)
	if len(nalus) != 3 {
		t.Fatalf("expected 3 NALUs, got %d", len(nalus))
	}
	if nalus[0][0]&0x1F != 7 || nalus[1][0]&0x1F != 8 || nalus[2][0]&0x1F != 5 {
		t.Fatalf("unexpected NALU types: %d, %d, %d", nalus[0][0]&0x1F, nalus[1][0]&0x1F, nalus[2][0]&0x1F)
	}

	m := NewMuxer(1280, 720)
	initSeg, mediaSeg := m.WriteFrame(raw, 1000)
	if len(initSeg) == 0 {
		t.Fatalf("expected non-empty init segment")
	}
	if len(mediaSeg) == 0 {
		t.Fatalf("expected non-empty media segment")
	}
	if m.CodecString() != "avc1.4d001f" {
		t.Fatalf("expected codec avc1.4d001f, got %s", m.CodecString())
	}
	if string(initSeg[4:8]) != "ftyp" {
		t.Fatalf("init segment must start with ftyp, got %q", string(initSeg[4:8]))
	}
	if string(mediaSeg[4:8]) != "moof" {
		t.Fatalf("media segment must start with moof, got %q", string(mediaSeg[4:8]))
	}
}
