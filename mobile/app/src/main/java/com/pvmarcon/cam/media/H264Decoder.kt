package com.pvmarcon.cam.media

import android.media.MediaCodec
import android.media.MediaFormat
import android.view.Surface
import java.nio.ByteBuffer

/**
 * Zero-copy hardware H.264 Annex-B decoder rendering directly to a SurfaceView surface.
 */
class H264Decoder {
    private val lock = Any()
    private var codec: MediaCodec? = null
    private var surface: Surface? = null
    private var width = 1280
    private var height = 720
    private var configured = false
    private val bufInfo = MediaCodec.BufferInfo()

    fun setSurface(s: Surface?) {
        synchronized(lock) {
            if (surface === s) return
            releaseCodecLocked()
            surface = s
        }
    }

    fun setVideoSize(w: Int, h: Int) {
        synchronized(lock) {
            if (w > 0 && h > 0 && (w != width || h != height)) {
                width = w
                height = h
                releaseCodecLocked()
            }
        }
    }

    fun decode(annexB: ByteArray, ptsMs: Int, isKeyframe: Boolean) {
        synchronized(lock) {
            val surf = surface ?: return
            if (!surf.isValid) return

            if (!configured) {
                if (!isKeyframe && !containsSps(annexB)) return
                if (!initCodecLocked(surf, annexB)) return
            }

            val c = codec ?: return
            try {
                val inIdx = c.dequeueInputBuffer(15_000)
                if (inIdx >= 0) {
                    val inBuf = c.getInputBuffer(inIdx) ?: return
                    inBuf.clear()
                    if (annexB.size <= inBuf.capacity()) {
                        inBuf.put(annexB)
                        val flags = if (isKeyframe) MediaCodec.BUFFER_FLAG_KEY_FRAME else 0
                        c.queueInputBuffer(inIdx, 0, annexB.size, ptsMs.toLong() * 1000L, flags)
                    } else {
                        c.queueInputBuffer(inIdx, 0, 0, 0, 0)
                    }
                }

                while (true) {
                    val outIdx = c.dequeueOutputBuffer(bufInfo, 0)
                    when {
                        outIdx >= 0 -> c.releaseOutputBuffer(outIdx, true)
                        outIdx == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED -> continue
                        else -> break
                    }
                }
            } catch (_: Exception) {
                releaseCodecLocked()
            }
        }
    }

    fun release() {
        synchronized(lock) {
            releaseCodecLocked()
            surface = null
        }
    }

    private fun initCodecLocked(surf: Surface, keyframe: ByteArray): Boolean {
        return try {
            val (sps, pps) = extractSpsPps(keyframe)
            val format = MediaFormat.createVideoFormat(MediaFormat.MIMETYPE_VIDEO_AVC, width, height)
            if (sps != null) format.setByteBuffer("csd-0", ByteBuffer.wrap(sps))
            if (pps != null) format.setByteBuffer("csd-1", ByteBuffer.wrap(pps))
            format.setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, 512 * 1024)

            val c = MediaCodec.createDecoderByType(MediaFormat.MIMETYPE_VIDEO_AVC)
            c.configure(format, surf, null, 0)
            c.start()
            codec = c
            configured = true
            true
        } catch (_: Exception) {
            releaseCodecLocked()
            false
        }
    }

    private fun releaseCodecLocked() {
        configured = false
        try { codec?.stop() } catch (_: Exception) {}
        try { codec?.release() } catch (_: Exception) {}
        codec = null
    }

    private fun containsSps(data: ByteArray): Boolean = extractSpsPps(data).first != null

    private fun extractSpsPps(data: ByteArray): Pair<ByteArray?, ByteArray?> {
        var sps: ByteArray? = null
        var pps: ByteArray? = null
        val starts = ArrayList<Int>(4)
        var i = 0
        while (i + 3 < data.size) {
            if (data[i] == 0.toByte() && data[i + 1] == 0.toByte()) {
                if (data[i + 2] == 1.toByte()) {
                    starts.add(i)
                    i += 3
                    continue
                } else if (i + 4 < data.size && data[i + 2] == 0.toByte() && data[i + 3] == 1.toByte()) {
                    starts.add(i)
                    i += 4
                    continue
                }
            }
            i++
        }
        for (idx in starts.indices) {
            val start = starts[idx]
            val end = if (idx + 1 < starts.size) starts[idx + 1] else data.size
            val scLen = if (data[start + 2] == 1.toByte()) 3 else 4
            if (start + scLen >= end) continue
            val nalType = data[start + scLen].toInt() and 0x1F
            if (nalType == 7 && sps == null) sps = data.copyOfRange(start, end)
            if (nalType == 8 && pps == null) pps = data.copyOfRange(start, end)
        }
        return sps to pps
    }
}
