package ppcs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// PPCS UDP transport packet types (magic byte 0xF1).
const (
	MagicTransport byte = 0xF1

	PktLanSearch byte = 0x30
	PktPunch     byte = 0x41
	PktP2PRdy    byte = 0x42
	PktP2PRdyEx  byte = 0x43
	PktDRW       byte = 0xD0
	PktDRWAck    byte = 0xD1
	PktAlive     byte = 0xE0
	PktAliveAck  byte = 0xE1
	PktClose     byte = 0xF0

	DiscoveryPort = 32108

	ChannelCommand byte = 0
	ChannelTalk    byte = 1
	ChannelLive    byte = 2
)

// V360 Pro / CloudBirds application layer constants.
const (
	CmdChannelMagic uint32 = 0x76768888

	CmdLiveStart       uint32 = 0x0001
	CmdLiveStartResp   uint32 = 0x0002
	CmdLiveStop        uint32 = 0x0003
	CmdAudioStart      uint32 = 0x0004
	CmdAudioStop       uint32 = 0x0005
	CmdSpeakerStart    uint32 = 0x0006
	CmdSpeakerStop     uint32 = 0x0007
	CmdLogin           uint32 = 0x0010
	CmdSetRecordMode   uint32 = 0x0310
	CmdSetMotionDetect uint32 = 0x0324
	CmdGetDeviceInfo   uint32 = 0x0330
	CmdDeviceInfoResp  uint32 = 0x0331
	CmdSetTimezone     uint32 = 0x0473
	CmdPTZ             uint32 = 0x1001
	CmdSetPosition     uint32 = 0x1008
	CmdOrigin          uint32 = 0x100E
	CmdSetVolume       uint32 = 0x811A

	VideoFrameFlag  uint32 = 428216305 // 0x19861001
	AudioFrameFlag  uint32 = 428216306 // 0x19861002
	StartFrameFlag  uint32 = 428213528 // 0x19860518
	EndFrameFlag    uint32 = 553649432 // 0x20FFFB18
	TargetFrameFlag uint32 = 428213536 // 0x19860520

	CodecVideoH264 uint32 = 3
	CodecVideoH265 uint32 = 5
	CodecAudioG711 uint32 = 82

	VFrameH264I uint32 = 1
	VFrameH264P uint32 = 2
	VFrameH264B uint32 = 3
	VFrameH265I uint32 = 17
)

// Direction represents PTZ movement directions.
type Direction uint8

const (
	DirStop      Direction = 0
	DirUp        Direction = 1
	DirDown      Direction = 2
	DirLeft      Direction = 3
	DirUpLeft    Direction = 4
	DirDownLeft  Direction = 5
	DirRight     Direction = 6
	DirUpRight   Direction = 7
	DirDownRight Direction = 8
)

// ParseDirection maps string direction names to protocol Direction codes.
func ParseDirection(s string) (Direction, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "stop", "none", "":
		return DirStop, nil
	case "up", "forward":
		return DirUp, nil
	case "down", "back", "backward":
		return DirDown, nil
	case "left":
		return DirLeft, nil
	case "up-left", "up_left":
		return DirUpLeft, nil
	case "down-left", "down_left":
		return DirDownLeft, nil
	case "right":
		return DirRight, nil
	case "up-right", "up_right":
		return DirUpRight, nil
	case "down-right", "down_right":
		return DirDownRight, nil
	default:
		return DirStop, fmt.Errorf("unknown PTZ direction: %q", s)
	}
}

// DID represents a 20-byte PPCS Device Identifier.
type DID struct {
	Prefix string
	Serial uint32
	Check  string
	Raw    [20]byte
}

func (d DID) String() string {
	return fmt.Sprintf("%s-%06d-%s", d.Prefix, d.Serial, d.Check)
}

func ParseDID(b []byte) (DID, error) {
	if len(b) < 20 {
		return DID{}, errors.New("DID must be at least 20 bytes")
	}
	var out DID
	copy(out.Raw[:], b[:20])
	out.Prefix = trimNullString(b[0:8])
	out.Serial = binary.BigEndian.Uint32(b[8:12])
	out.Check = trimNullString(b[12:20])
	return out, nil
}

func trimNullString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return string(b[:i])
	}
	return string(b)
}

// Transport packet builders.

func BuildLanSearch() []byte {
	return []byte{MagicTransport, PktLanSearch, 0x00, 0x00}
}

func BuildP2PRdy(did [20]byte) []byte {
	pkt := make([]byte, 24)
	pkt[0] = MagicTransport
	pkt[1] = PktP2PRdy
	binary.BigEndian.PutUint16(pkt[2:4], 20)
	copy(pkt[4:24], did[:])
	return pkt
}

func BuildAlive() []byte {
	return []byte{MagicTransport, PktAlive, 0x00, 0x00}
}

func BuildAliveAck() []byte {
	return []byte{MagicTransport, PktAliveAck, 0x00, 0x00}
}

func BuildClose() []byte {
	return []byte{MagicTransport, PktClose, 0x00, 0x00}
}

func BuildDRW(channel byte, seq uint16, payload []byte) []byte {
	pkt := make([]byte, 8+len(payload))
	pkt[0] = MagicTransport
	pkt[1] = PktDRW
	binary.BigEndian.PutUint16(pkt[2:4], uint16(4+len(payload)))
	pkt[4] = 0xD1
	pkt[5] = channel
	binary.BigEndian.PutUint16(pkt[6:8], seq)
	copy(pkt[8:], payload)
	return pkt
}

func BuildDRWAck(channel byte, seqs ...uint16) []byte {
	n := len(seqs)
	if n == 0 {
		return nil
	}
	pkt := make([]byte, 8+2*n)
	pkt[0] = MagicTransport
	pkt[1] = PktDRWAck
	binary.BigEndian.PutUint16(pkt[2:4], uint16(4+2*n))
	pkt[4] = 0xD1
	pkt[5] = channel
	binary.BigEndian.PutUint16(pkt[6:8], uint16(n))
	for i, s := range seqs {
		binary.BigEndian.PutUint16(pkt[8+2*i:10+2*i], s)
	}
	return pkt
}

// Application layer command frame builders (Channel 0).

func BuildCommandFrame(cmdID uint32, payload []byte) []byte {
	buf := make([]byte, 24+len(payload))
	binary.LittleEndian.PutUint32(buf[0:4], CmdChannelMagic)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(payload)))
	binary.LittleEndian.PutUint32(buf[8:12], cmdID)
	copy(buf[24:], payload)
	return buf
}

func BuildLoginFrame(password string, share bool, userID uint32) []byte {
	payload := make([]byte, 72)
	copy(payload[:64], []byte(password))
	if share {
		payload[64] = 0xEF
	}
	binary.LittleEndian.PutUint32(payload[68:72], userID)
	return BuildCommandFrame(CmdLogin, payload)
}

func BuildGetDeviceInfoFrame() []byte {
	payload := make([]byte, 4)
	return BuildCommandFrame(CmdGetDeviceInfo, payload)
}

func BuildLiveStartFrame(resolution, streamType, channel uint32) []byte {
	payload := make([]byte, 20)
	binary.LittleEndian.PutUint32(payload[0:4], resolution)
	binary.LittleEndian.PutUint32(payload[4:8], streamType)
	binary.LittleEndian.PutUint32(payload[8:12], channel)
	return BuildCommandFrame(CmdLiveStart, payload)
}

func BuildLiveStopFrame() []byte {
	return BuildCommandFrame(CmdLiveStop, make([]byte, 4))
}

func BuildAudioStartFrame(channel uint32) []byte {
	p := make([]byte, 4)
	binary.LittleEndian.PutUint32(p, channel)
	return BuildCommandFrame(CmdAudioStart, p)
}

func BuildAudioStopFrame(channel uint32) []byte {
	p := make([]byte, 4)
	binary.LittleEndian.PutUint32(p, channel)
	return BuildCommandFrame(CmdAudioStop, p)
}

func BuildSpeakerStartFrame() []byte {
	p := make([]byte, 16)
	binary.LittleEndian.PutUint32(p[0:4], 0)
	binary.LittleEndian.PutUint32(p[4:8], CodecAudioG711)
	binary.LittleEndian.PutUint32(p[8:12], 320)
	return BuildCommandFrame(CmdSpeakerStart, p)
}

func BuildSpeakerStopFrame() []byte {
	return BuildCommandFrame(CmdSpeakerStop, make([]byte, 4))
}

func BuildPTZFrame(dir Direction, speed byte, channel byte) []byte {
	p := []byte{byte(dir), 0x08, 0, 0, 0, speed, channel, 0}
	return BuildCommandFrame(CmdPTZ, p)
}

func BuildOriginFrame() []byte {
	p := make([]byte, 4)
	binary.LittleEndian.PutUint32(p, 1)
	return BuildCommandFrame(CmdOrigin, p)
}

func BuildSetVolumeFrame(audioIn, audioOut uint32) []byte {
	p := make([]byte, 8)
	binary.LittleEndian.PutUint32(p[0:4], audioIn)
	binary.LittleEndian.PutUint32(p[4:8], audioOut)
	return BuildCommandFrame(CmdSetVolume, p)
}

func BuildSetMotionDetectFrame(channel, sensitivity uint32) []byte {
	p := make([]byte, 8)
	binary.LittleEndian.PutUint32(p[0:4], channel)
	binary.LittleEndian.PutUint32(p[4:8], sensitivity)
	return BuildCommandFrame(CmdSetMotionDetect, p)
}

// BuildTalkAudioFrame builds a talk audio frame for PPCS Channel 1 (G.711A).
func BuildTalkAudioFrame(g711a []byte, pts uint32) []byte {
	buf := make([]byte, 16+len(g711a))
	binary.LittleEndian.PutUint32(buf[0:4], AudioFrameFlag)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(g711a)))
	binary.LittleEndian.PutUint32(buf[8:12], pts)
	binary.LittleEndian.PutUint32(buf[12:16], CodecAudioG711)
	copy(buf[16:], g711a)
	return buf
}

// Command response structs & parsers.

type CommandHeader struct {
	PayloadLen uint32
	CmdID      uint32
	Sub        byte
}

func ParseCommandHeader(b []byte) (CommandHeader, error) {
	if len(b) < 24 {
		return CommandHeader{}, errors.New("command header shorter than 24 bytes")
	}
	magic := binary.LittleEndian.Uint32(b[0:4])
	if magic != CmdChannelMagic {
		return CommandHeader{}, fmt.Errorf("unexpected command magic 0x%08x", magic)
	}
	return CommandHeader{
		PayloadLen: binary.LittleEndian.Uint32(b[4:8]),
		CmdID:      binary.LittleEndian.Uint32(b[8:12]),
		Sub:        b[16],
	}, nil
}

type DeviceInfo struct {
	Model       string `json:"model"`
	Vendor      string `json:"vendor"`
	Firmware    string `json:"firmware"`
	VersionDate uint32 `json:"versionDate"`
	Channel     uint32 `json:"channel"`
	SDTotalMB   int32  `json:"sdTotalMb"`
	SDFreeMB    int32  `json:"sdFreeMb"`
	SupportH265 bool   `json:"supportH265"`
}

func ParseDeviceInfo(p []byte) (DeviceInfo, error) {
	if len(p) < 60 {
		return DeviceInfo{}, fmt.Errorf("device info payload too short: %d", len(p))
	}
	// Some firmware variants prepend a 4-byte result prefix (offset 4 vs 0).
	// Detect by checking whether p[0:16] contains printable ASCII model (e.g. "YG").
	offset := 0
	if p[0] == 0 && p[1] == 0 && p[2] == 0 && p[3] == 0 && len(p) >= 64 {
		offset = 4
	}
	model := trimNullString(p[offset : offset+16])
	vendor := trimNullString(p[offset+16 : offset+32])
	verDate := binary.LittleEndian.Uint32(p[offset+32 : offset+36])
	ch := binary.LittleEndian.Uint32(p[offset+36 : offset+40])
	total := int32(binary.LittleEndian.Uint32(p[offset+40 : offset+44]))
	free := int32(binary.LittleEndian.Uint32(p[offset+44 : offset+48]))
	v1 := binary.LittleEndian.Uint16(p[offset+48 : offset+50])
	v2 := binary.LittleEndian.Uint16(p[offset+50 : offset+52])
	v3 := binary.LittleEndian.Uint16(p[offset+52 : offset+54])
	feat := p[offset+55]

	return DeviceInfo{
		Model:       model,
		Vendor:      vendor,
		Firmware:    fmt.Sprintf("V%d.%d.%d.%d", v1, v2, v3, verDate),
		VersionDate: verDate,
		Channel:     ch,
		SDTotalMB:   total,
		SDFreeMB:    free,
		SupportH265: (feat & 0x40) != 0,
	}, nil
}

type LiveStartInfo struct {
	VideoCodec uint32 `json:"videoCodec"`
	Width      uint32 `json:"width"`
	Height     uint32 `json:"height"`
	AudioCodec uint32 `json:"audioCodec"`
	Result     uint32 `json:"result"`
}

func ParseLiveStartResp(p []byte) (LiveStartInfo, error) {
	if len(p) < 20 {
		return LiveStartInfo{}, fmt.Errorf("live start response too short: %d", len(p))
	}
	off := 0
	if len(p) >= 28 && binary.LittleEndian.Uint32(p[0:4]) == 0 && binary.LittleEndian.Uint32(p[4:8]) > 0 {
		off = 4
	}
	return LiveStartInfo{
		VideoCodec: binary.LittleEndian.Uint32(p[off : off+4]),
		Width:      binary.LittleEndian.Uint32(p[off+4 : off+8]),
		Height:     binary.LittleEndian.Uint32(p[off+8 : off+12]),
		AudioCodec: binary.LittleEndian.Uint32(p[off+12 : off+16]),
		Result:     binary.LittleEndian.Uint32(p[off+16 : off+20]),
	}, nil
}

// LiveAVHeader is the 32-byte media frame header on PPCS Channel 2.
type LiveAVHeader struct {
	Flag        uint32
	Length      uint32
	PTS         uint32
	FrameType   uint32
	FrameCount  uint32
	OnlineCount uint32
	CodecID     uint32
	Reserved    [4]byte
}

func (h LiveAVHeader) IsVideo() bool {
	return h.Flag == VideoFrameFlag || h.Flag == StartFrameFlag || h.Flag == TargetFrameFlag || h.CodecID == CodecVideoH264 || h.CodecID == CodecVideoH265
}

func (h LiveAVHeader) IsAudio() bool {
	return h.Flag == AudioFrameFlag || h.CodecID == CodecAudioG711
}

func (h LiveAVHeader) IsKeyframe() bool {
	return h.FrameType == VFrameH264I || h.FrameType == VFrameH265I
}

func ParseLiveAVHeader(b []byte) (LiveAVHeader, error) {
	if len(b) < 32 {
		return LiveAVHeader{}, errors.New("live AV header shorter than 32 bytes")
	}
	var h LiveAVHeader
	h.Flag = binary.LittleEndian.Uint32(b[0:4])
	h.Length = binary.LittleEndian.Uint32(b[4:8])
	h.PTS = binary.LittleEndian.Uint32(b[8:12])
	h.FrameType = binary.LittleEndian.Uint32(b[12:16])
	h.FrameCount = binary.LittleEndian.Uint32(b[16:20])
	h.OnlineCount = binary.LittleEndian.Uint32(b[20:24])
	h.CodecID = binary.LittleEndian.Uint32(b[24:28])
	copy(h.Reserved[:], b[28:32])
	return h, nil
}
