package com.pvmarcon.cam.ppcs

import java.nio.ByteBuffer
import java.nio.ByteOrder

object PpcsProtocol {
    const val MAGIC_TRANSPORT: Byte = 0xF1.toByte()

    const val PKT_LAN_SEARCH: Byte = 0x30
    const val PKT_PUNCH: Byte = 0x41
    const val PKT_P2P_RDY: Byte = 0x42
    const val PKT_DRW: Byte = 0xD0.toByte()
    const val PKT_DRW_ACK: Byte = 0xD1.toByte()
    const val PKT_ALIVE: Byte = 0xE0.toByte()
    const val PKT_ALIVE_ACK: Byte = 0xE1.toByte()
    const val PKT_CLOSE: Byte = 0xF0.toByte()

    const val DISCOVERY_PORT = 32108

    const val CH_COMMAND: Byte = 0
    const val CH_TALK: Byte = 1
    const val CH_LIVE: Byte = 2

    const val CMD_CHANNEL_MAGIC = 0x76768888

    const val CMD_LIVE_START = 0x0001
    const val CMD_LIVE_START_RESP = 0x0002
    const val CMD_LIVE_STOP = 0x0003
    const val CMD_AUDIO_START = 0x0004
    const val CMD_AUDIO_STOP = 0x0005
    const val CMD_SPEAKER_START = 0x0006
    const val CMD_SPEAKER_STOP = 0x0007
    const val CMD_LOGIN = 0x0010
    const val CMD_GET_DEVICE_INFO = 0x0330
    const val CMD_DEVICE_INFO_RESP = 0x0331
    const val CMD_PTZ = 0x1001
    const val CMD_ORIGIN = 0x100E

    const val VIDEO_FRAME_FLAG = 428216305
    const val AUDIO_FRAME_FLAG = 428216306
    const val START_FRAME_FLAG = 428213528
    const val END_FRAME_FLAG = 553649432
    const val TARGET_FRAME_FLAG = 428213536

    const val CODEC_VIDEO_H264 = 3
    const val CODEC_AUDIO_G711A = 82

    const val DIR_STOP = 0
    const val DIR_UP = 1
    const val DIR_DOWN = 2
    const val DIR_LEFT = 3
    const val DIR_UP_LEFT = 4
    const val DIR_DOWN_LEFT = 5
    const val DIR_RIGHT = 6
    const val DIR_UP_RIGHT = 7
    const val DIR_DOWN_RIGHT = 8

    val LAN_SEARCH = byteArrayOf(MAGIC_TRANSPORT, PKT_LAN_SEARCH, 0, 0)
    val ALIVE = byteArrayOf(MAGIC_TRANSPORT, PKT_ALIVE, 0, 0)
    val ALIVE_ACK = byteArrayOf(MAGIC_TRANSPORT, PKT_ALIVE_ACK, 0, 0)
    val CLOSE = byteArrayOf(MAGIC_TRANSPORT, PKT_CLOSE, 0, 0)

    data class Did(val prefix: String, val serial: Long, val check: String, val raw: ByteArray) {
        override fun toString(): String = "%s-%06d-%s".format(prefix, serial, check)
    }

    data class DeviceInfo(
        val model: String,
        val vendor: String,
        val firmware: String
    )

    data class LiveAVHeader(
        val flag: Int,
        val length: Int,
        val pts: Int,
        val frameType: Int,
        val frameCount: Int,
        val onlineCount: Int,
        val codecId: Int
    ) {
        val isAudio: Boolean get() = flag == AUDIO_FRAME_FLAG || codecId == CODEC_AUDIO_G711A
        val isVideo: Boolean get() = !isAudio && (flag == VIDEO_FRAME_FLAG || flag == START_FRAME_FLAG || flag == TARGET_FRAME_FLAG || codecId == CODEC_VIDEO_H264)
        val isKeyframe: Boolean get() = frameType == 1 || frameType == 17
    }

    fun parseDid(buf: ByteArray, offset: Int): Did {
        val raw = buf.copyOfRange(offset, offset + 20)
        val prefix = trimNull(raw, 0, 8)
        val serial = ((raw[8].toLong() and 0xFF) shl 24) or
            ((raw[9].toLong() and 0xFF) shl 16) or
            ((raw[10].toLong() and 0xFF) shl 8) or
            (raw[11].toLong() and 0xFF)
        val check = trimNull(raw, 12, 8)
        return Did(prefix, serial, check, raw)
    }

    fun trimNull(b: ByteArray, off: Int, len: Int): String {
        var end = off
        val max = minOf(off + len, b.size)
        while (end < max && b[end] != 0.toByte()) end++
        return String(b, off, end - off, Charsets.UTF_8)
    }

    fun buildP2PRdy(didRaw: ByteArray): ByteArray {
        val pkt = ByteArray(24)
        pkt[0] = MAGIC_TRANSPORT
        pkt[1] = PKT_P2P_RDY
        pkt[2] = 0
        pkt[3] = 20
        System.arraycopy(didRaw, 0, pkt, 4, 20)
        return pkt
    }

    fun buildDrw(channel: Byte, seq: Int, payload: ByteArray, off: Int = 0, len: Int = payload.size): ByteArray {
        val pkt = ByteArray(8 + len)
        val totalLen = 4 + len
        pkt[0] = MAGIC_TRANSPORT
        pkt[1] = PKT_DRW
        pkt[2] = ((totalLen shr 8) and 0xFF).toByte()
        pkt[3] = (totalLen and 0xFF).toByte()
        pkt[4] = 0xD1.toByte()
        pkt[5] = channel
        pkt[6] = ((seq shr 8) and 0xFF).toByte()
        pkt[7] = (seq and 0xFF).toByte()
        System.arraycopy(payload, off, pkt, 8, len)
        return pkt
    }

    fun buildDrwAck(channel: Byte, seq: Int): ByteArray = byteArrayOf(
        MAGIC_TRANSPORT,
        PKT_DRW_ACK,
        0x00, 0x06,
        0xD1.toByte(),
        channel,
        0x00, 0x01,
        ((seq shr 8) and 0xFF).toByte(),
        (seq and 0xFF).toByte()
    )

    fun buildCommandFrame(cmdId: Int, payload: ByteArray): ByteArray {
        val bb = ByteBuffer.allocate(24 + payload.size).order(ByteOrder.LITTLE_ENDIAN)
        bb.putInt(CMD_CHANNEL_MAGIC)
        bb.putInt(payload.size)
        bb.putInt(cmdId)
        bb.putInt(0)
        bb.putInt(0)
        bb.putInt(0)
        bb.put(payload)
        return bb.array()
    }

    fun buildLoginFrame(password: String = "", userId: Int = 0): ByteArray {
        val payload = ByteArray(72)
        val pw = password.toByteArray(Charsets.UTF_8)
        System.arraycopy(pw, 0, payload, 0, minOf(pw.size, 64))
        ByteBuffer.wrap(payload, 68, 4).order(ByteOrder.LITTLE_ENDIAN).putInt(userId)
        return buildCommandFrame(CMD_LOGIN, payload)
    }

    fun buildGetDeviceInfoFrame(): ByteArray = buildCommandFrame(CMD_GET_DEVICE_INFO, ByteArray(4))

    fun buildLiveStartFrame(): ByteArray {
        val bb = ByteBuffer.allocate(20).order(ByteOrder.LITTLE_ENDIAN)
        bb.putInt(1) // resolution
        bb.putInt(2) // stream_type
        bb.putInt(0) // channel
        return buildCommandFrame(CMD_LIVE_START, bb.array())
    }

    fun buildLiveStopFrame(): ByteArray = buildCommandFrame(CMD_LIVE_STOP, ByteArray(4))

    fun buildAudioStartFrame(): ByteArray = buildCommandFrame(CMD_AUDIO_START, ByteArray(4))

    fun buildAudioStopFrame(): ByteArray = buildCommandFrame(CMD_AUDIO_STOP, ByteArray(4))

    fun buildSpeakerStartFrame(): ByteArray {
        val bb = ByteBuffer.allocate(16).order(ByteOrder.LITTLE_ENDIAN)
        bb.putInt(0)
        bb.putInt(CODEC_AUDIO_G711A)
        bb.putInt(320)
        return buildCommandFrame(CMD_SPEAKER_START, bb.array())
    }

    fun buildSpeakerStopFrame(): ByteArray = buildCommandFrame(CMD_SPEAKER_STOP, ByteArray(4))

    fun buildPtzFrame(direction: Int, speed: Int = 0): ByteArray {
        val payload = byteArrayOf(direction.toByte(), 0x08, 0, 0, 0, speed.toByte(), 0, 0)
        return buildCommandFrame(CMD_PTZ, payload)
    }

    fun buildOriginFrame(): ByteArray {
        val bb = ByteBuffer.allocate(4).order(ByteOrder.LITTLE_ENDIAN).putInt(1)
        return buildCommandFrame(CMD_ORIGIN, bb.array())
    }

    fun buildTalkAudioFrame(g711a: ByteArray, pts: Int): ByteArray {
        val bb = ByteBuffer.allocate(16 + g711a.size).order(ByteOrder.LITTLE_ENDIAN)
        bb.putInt(AUDIO_FRAME_FLAG)
        bb.putInt(g711a.size)
        bb.putInt(pts)
        bb.putInt(CODEC_AUDIO_G711A)
        bb.put(g711a)
        return bb.array()
    }

    fun parseDeviceInfo(p: ByteArray): DeviceInfo? {
        if (p.size < 60) return null
        val off = if (p[0] == 0.toByte() && p[1] == 0.toByte() && p[2] == 0.toByte() && p[3] == 0.toByte() && p.size >= 64) 4 else 0
        val model = trimNull(p, off, 16)
        val vendor = trimNull(p, off + 16, 16)
        val bb = ByteBuffer.wrap(p).order(ByteOrder.LITTLE_ENDIAN)
        val verDate = bb.getInt(off + 32).toLong() and 0xFFFFFFFFL
        val v1 = bb.getShort(off + 48).toInt() and 0xFFFF
        val v2 = bb.getShort(off + 50).toInt() and 0xFFFF
        val v3 = bb.getShort(off + 52).toInt() and 0xFFFF
        return DeviceInfo(model, vendor, "V$v1.$v2.$v3.$verDate")
    }

    fun isValidLiveFlag(flag: Int): Boolean =
        flag == START_FRAME_FLAG || flag == VIDEO_FRAME_FLAG || flag == AUDIO_FRAME_FLAG || flag == TARGET_FRAME_FLAG || flag == END_FRAME_FLAG

    fun parseLiveAVHeader(buf: ByteArray, offset: Int): LiveAVHeader {
        val bb = ByteBuffer.wrap(buf, offset, 32).order(ByteOrder.LITTLE_ENDIAN)
        return LiveAVHeader(
            flag = bb.int,
            length = bb.int,
            pts = bb.int,
            frameType = bb.int,
            frameCount = bb.int,
            onlineCount = bb.int,
            codecId = bb.int
        )
    }
}
