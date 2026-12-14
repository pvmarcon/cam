package fmp4

import (
	"encoding/binary"
	"fmt"
)

const Timescale = 90000

// SplitAnnexB splits an H.264 Annex-B byte slice into raw NALU slices (without start codes).
func SplitAnnexB(data []byte) [][]byte {
	var nalus [][]byte
	n := len(data)
	i := 0

	findStart := func(from int) (pos, scLen int) {
		for j := from; j+2 < n; j++ {
			if data[j] == 0 && data[j+1] == 0 {
				if data[j+2] == 1 {
					return j, 3
				}
				if j+3 < n && data[j+2] == 0 && data[j+3] == 1 {
					return j, 4
				}
			}
		}
		return -1, 0
	}

	pos, scLen := findStart(i)
	for pos >= 0 {
		start := pos + scLen
		nextPos, nextSc := findStart(start)
		var end int
		if nextPos < 0 {
			end = n
		} else {
			end = nextPos
		}
		for end > start && data[end-1] == 0 {
			end--
		}
		if end > start {
			nalus = append(nalus, data[start:end])
		}
		pos, scLen = nextPos, nextSc
	}
	return nalus
}

// Muxer converts live H.264 Annex-B frames into MSE-compatible fragmented MP4 segments.
type Muxer struct {
	width  uint16
	height uint16

	sps     []byte
	pps     []byte
	initSeg []byte
	codec   string

	seqNum      uint32
	baseDecode  uint64
	lastPTS     uint32
	hasLastPTS  bool
	defaultDur  uint32
}

// NewMuxer creates a new live H.264 fMP4 muxer.
func NewMuxer(width, height uint16) *Muxer {
	if width == 0 {
		width = 1280
	}
	if height == 0 {
		height = 720
	}
	return &Muxer{
		width:      width,
		height:     height,
		defaultDur: Timescale / 20, // 20 fps fallback (4500 ticks)
	}
}

// Ready reports whether SPS and PPS have been observed and the init segment is ready.
func (m *Muxer) Ready() bool {
	return len(m.initSeg) > 0
}

// CodecString returns the RFC 6381 codec string (e.g., "avc1.4d001f").
func (m *Muxer) CodecString() string {
	return m.codec
}

// InitSegment returns the ftyp+moov initialization segment.
func (m *Muxer) InitSegment() []byte {
	return m.initSeg
}

// WriteFrame ingests one H.264 Annex-B access unit and returns:
//   - initSeg (non-nil only when the init segment is newly generated or updated)
//   - mediaSeg (moof+mdat for this frame, nil if waiting for SPS/PPS or no VCL NALUs)
func (m *Muxer) WriteFrame(annexB []byte, ptsMs uint32) (initSeg []byte, mediaSeg []byte) {
	nalus := SplitAnnexB(annexB)
	if len(nalus) == 0 {
		return nil, nil
	}

	var (
		vcl       [][]byte
		isKey     bool
		spsChange bool
	)

	for _, nalu := range nalus {
		nalType := nalu[0] & 0x1F
		switch nalType {
		case 7: // SPS
			if !bytesEqual(m.sps, nalu) {
				m.sps = append([]byte(nil), nalu...)
				spsChange = true
			}
		case 8: // PPS
			if !bytesEqual(m.pps, nalu) {
				m.pps = append([]byte(nil), nalu...)
				spsChange = true
			}
		case 5: // IDR slice
			isKey = true
			vcl = append(vcl, nalu)
		case 1: // Non-IDR slice
			vcl = append(vcl, nalu)
		case 6, 9: // SEI / AUD — skip for clean avc1 segments
			continue
		default:
			vcl = append(vcl, nalu)
		}
	}

	if spsChange && len(m.sps) >= 4 && len(m.pps) > 0 {
		m.codec = fmt.Sprintf("avc1.%02x%02x%02x", m.sps[1], m.sps[2], m.sps[3])
		m.initSeg = buildInitSegment(m.sps, m.pps, m.width, m.height)
		initSeg = m.initSeg
	}

	if len(m.initSeg) == 0 || len(vcl) == 0 {
		return initSeg, nil
	}

	// Compute frame duration in 90kHz ticks from millisecond PTS delta.
	dur := m.defaultDur
	if m.hasLastPTS {
		deltaMs := ptsMs - m.lastPTS
		if deltaMs >= 10 && deltaMs <= 1000 {
			dur = deltaMs * (Timescale / 1000)
			// Smooth defaultDur slightly toward observed frame cadence.
			m.defaultDur = (m.defaultDur*3 + dur) / 4
		}
	}
	m.lastPTS = ptsMs
	m.hasLastPTS = true

	// Build length-prefixed AVCC sample payload.
	sampleSize := 0
	for _, nalu := range vcl {
		sampleSize += 4 + len(nalu)
	}
	sample := make([]byte, sampleSize)
	off := 0
	for _, nalu := range vcl {
		binary.BigEndian.PutUint32(sample[off:off+4], uint32(len(nalu)))
		copy(sample[off+4:], nalu)
		off += 4 + len(nalu)
	}

	m.seqNum++
	mediaSeg = buildMediaSegment(m.seqNum, m.baseDecode, dur, sample, isKey)
	m.baseDecode += uint64(dur)
	return initSeg, mediaSeg
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ISO BMFF box helpers.

func box(typ string, payload ...[]byte) []byte {
	size := 8
	for _, p := range payload {
		size += len(p)
	}
	out := make([]byte, size)
	binary.BigEndian.PutUint32(out[0:4], uint32(size))
	copy(out[4:8], typ[:4])
	off := 8
	for _, p := range payload {
		copy(out[off:], p)
		off += len(p)
	}
	return out
}

func fullBox(typ string, version byte, flags uint32, payload ...[]byte) []byte {
	hdr := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	all := make([][]byte, 0, 1+len(payload))
	all = append(all, hdr)
	all = append(all, payload...)
	return box(typ, all...)
}

func buildInitSegment(sps, pps []byte, width, height uint16) []byte {
	// ftyp
	ftypPayload := make([]byte, 24)
	copy(ftypPayload[0:4], "iso5")
	binary.BigEndian.PutUint32(ftypPayload[4:8], 0x200)
	copy(ftypPayload[8:12], "iso5")
	copy(ftypPayload[12:16], "iso6")
	copy(ftypPayload[16:20], "mp41")
	copy(ftypPayload[20:24], "avc1")
	ftyp := box("ftyp", ftypPayload)

	// mvhd (version 0, 96 bytes payload)
	mvhdP := make([]byte, 96)
	binary.BigEndian.PutUint32(mvhdP[8:12], Timescale)
	binary.BigEndian.PutUint32(mvhdP[16:20], 0x00010000) // rate 1.0
	binary.BigEndian.PutUint16(mvhdP[20:22], 0x0100)     // volume 1.0
	// unity matrix
	binary.BigEndian.PutUint32(mvhdP[32:36], 0x00010000)
	binary.BigEndian.PutUint32(mvhdP[48:52], 0x00010000)
	binary.BigEndian.PutUint32(mvhdP[64:68], 0x40000000)
	binary.BigEndian.PutUint32(mvhdP[92:96], 2) // next_track_ID
	mvhd := fullBox("mvhd", 0, 0, mvhdP)

	// tkhd (version 0, flags=3, 80 bytes payload)
	tkhdP := make([]byte, 80)
	binary.BigEndian.PutUint32(tkhdP[8:12], 1) // track_ID
	// unity matrix
	binary.BigEndian.PutUint32(tkhdP[36:40], 0x00010000)
	binary.BigEndian.PutUint32(tkhdP[52:56], 0x00010000)
	binary.BigEndian.PutUint32(tkhdP[68:72], 0x40000000)
	binary.BigEndian.PutUint32(tkhdP[72:76], uint32(width)<<16)
	binary.BigEndian.PutUint32(tkhdP[76:80], uint32(height)<<16)
	tkhd := fullBox("tkhd", 0, 0x000003, tkhdP)

	// mdhd (version 0, 20 bytes payload)
	mdhdP := make([]byte, 20)
	binary.BigEndian.PutUint32(mdhdP[8:12], Timescale)
	binary.BigEndian.PutUint16(mdhdP[16:18], 0x55C4) // und language
	mdhd := fullBox("mdhd", 0, 0, mdhdP)

	// hdlr
	hdlrName := []byte("VideoHandler\x00")
	hdlrP := make([]byte, 20+len(hdlrName))
	copy(hdlrP[4:8], "vide")
	copy(hdlrP[20:], hdlrName)
	hdlr := fullBox("hdlr", 0, 0, hdlrP)

	// vmhd
	vmhd := fullBox("vmhd", 0, 1, make([]byte, 8))

	// dinf -> dref -> url
	urlBox := fullBox("url ", 0, 1)
	drefP := make([]byte, 4)
	binary.BigEndian.PutUint32(drefP, 1)
	dref := fullBox("dref", 0, 0, drefP, urlBox)
	dinf := box("dinf", dref)

	// avcC
	avcCP := make([]byte, 0, 11+len(sps)+len(pps))
	avcCP = append(avcCP,
		1,      // configurationVersion
		sps[1], // AVCProfileIndication
		sps[2], // profile_compatibility
		sps[3], // AVCLevelIndication
		0xFF,   // lengthSizeMinusOne = 3 (4-byte NALU lengths)
		0xE1,   // numOfSequenceParameterSets = 1
		byte(len(sps)>>8), byte(len(sps)),
	)
	avcCP = append(avcCP, sps...)
	avcCP = append(avcCP,
		1, // numOfPictureParameterSets = 1
		byte(len(pps)>>8), byte(len(pps)),
	)
	avcCP = append(avcCP, pps...)
	avcC := box("avcC", avcCP)

	// avc1 visual sample entry (78 bytes header + avcC)
	avc1P := make([]byte, 78)
	binary.BigEndian.PutUint16(avc1P[6:8], 1) // data_reference_index
	binary.BigEndian.PutUint16(avc1P[24:26], width)
	binary.BigEndian.PutUint16(avc1P[26:28], height)
	binary.BigEndian.PutUint32(avc1P[28:32], 0x00480000) // horiz 72 dpi
	binary.BigEndian.PutUint32(avc1P[32:36], 0x00480000) // vert 72 dpi
	binary.BigEndian.PutUint16(avc1P[40:42], 1)          // frame_count
	binary.BigEndian.PutUint16(avc1P[74:76], 0x0018)     // depth 24
	binary.BigEndian.PutUint16(avc1P[76:78], 0xFFFF)     // pre_defined = -1
	avc1 := box("avc1", avc1P, avcC)

	stsdCount := make([]byte, 4)
	binary.BigEndian.PutUint32(stsdCount, 1)
	stsd := fullBox("stsd", 0, 0, stsdCount, avc1)

	empty4 := make([]byte, 4)
	stts := fullBox("stts", 0, 0, empty4)
	stsc := fullBox("stsc", 0, 0, empty4)
	stsz := fullBox("stsz", 0, 0, make([]byte, 8))
	stco := fullBox("stco", 0, 0, empty4)

	stbl := box("stbl", stsd, stts, stsc, stsz, stco)
	minf := box("minf", vmhd, dinf, stbl)
	mdia := box("mdia", mdhd, hdlr, minf)
	trak := box("trak", tkhd, mdia)

	// mvex -> trex
	trexP := make([]byte, 20)
	binary.BigEndian.PutUint32(trexP[0:4], 1)          // track_ID
	binary.BigEndian.PutUint32(trexP[4:8], 1)          // default_sample_description_index
	binary.BigEndian.PutUint32(trexP[8:12], 4500)      // default_sample_duration
	binary.BigEndian.PutUint32(trexP[12:16], 0)        // default_sample_size
	binary.BigEndian.PutUint32(trexP[16:20], 0x01010000)
	trex := fullBox("trex", 0, 0, trexP)
	mvex := box("mvex", trex)

	moov := box("moov", mvhd, trak, mvex)

	out := make([]byte, 0, len(ftyp)+len(moov))
	out = append(out, ftyp...)
	out = append(out, moov...)
	return out
}

func buildMediaSegment(seqNum uint32, baseDecodeTime uint64, duration uint32, sample []byte, isKeyframe bool) []byte {
	// mfhd
	mfhdP := make([]byte, 4)
	binary.BigEndian.PutUint32(mfhdP, seqNum)
	mfhd := fullBox("mfhd", 0, 0, mfhdP)

	// tfhd (flags 0x020000 = default-base-is-moof)
	tfhdP := make([]byte, 4)
	binary.BigEndian.PutUint32(tfhdP, 1) // track_ID
	tfhd := fullBox("tfhd", 0, 0x020000, tfhdP)

	// tfdt (version 1, 64-bit baseMediaDecodeTime)
	tfdtP := make([]byte, 8)
	binary.BigEndian.PutUint64(tfdtP, baseDecodeTime)
	tfdt := fullBox("tfdt", 1, 0, tfdtP)

	// trun (flags 0x000701 = data-offset + sample-duration + sample-size + sample-flags)
	// Fixed trun payload size: 4(count) + 4(data_offset) + 12(1 sample) = 20 bytes -> total trun box = 32 bytes.
	sampleFlags := uint32(0x01010000) // non-sync
	if isKeyframe {
		sampleFlags = 0x02000000 // sync / IDR
	}

	buildMoof := func(dataOffset uint32) []byte {
		trunP := make([]byte, 20)
		binary.BigEndian.PutUint32(trunP[0:4], 1) // sample_count
		binary.BigEndian.PutUint32(trunP[4:8], dataOffset)
		binary.BigEndian.PutUint32(trunP[8:12], duration)
		binary.BigEndian.PutUint32(trunP[12:16], uint32(len(sample)))
		binary.BigEndian.PutUint32(trunP[16:20], sampleFlags)
		trun := fullBox("trun", 0, 0x000701, trunP)
		traf := box("traf", tfhd, tfdt, trun)
		return box("moof", mfhd, traf)
	}

	// Calculate exact moof size, then set data_offset = len(moof) + 8 (mdat header).
	tmpMoof := buildMoof(0)
	moof := buildMoof(uint32(len(tmpMoof) + 8))
	mdat := box("mdat", sample)

	out := make([]byte, 0, len(moof)+len(mdat))
	out = append(out, moof...)
	out = append(out, mdat...)
	return out
}
