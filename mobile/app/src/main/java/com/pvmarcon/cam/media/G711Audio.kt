package com.pvmarcon.cam.media

import android.annotation.SuppressLint
import android.media.AudioAttributes
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.AudioTrack
import android.media.MediaRecorder
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.PI
import kotlin.math.roundToInt
import kotlin.math.sin
import kotlin.math.tanh

/**
 * Low-latency G.711A (PCMA 8kHz) audio engine: AudioTrack playback + AudioRecord push-to-talk.
 */
class G711Audio {
    private val decodeTable = ShortArray(256) { i ->
        val v = i xor 0x55
        var t = (v and 0x0F) shl 4
        val seg = (v and 0x70) shr 4
        when (seg) {
            0 -> t += 8
            1 -> t += 0x108
            else -> t = (t + 0x108) shl (seg - 1)
        }
        (if ((v and 0x80) != 0) t else -t).toShort()
    }

    private val listenEnabled = AtomicBoolean(false)
    private var track: AudioTrack? = null
    private var pcmBuf = ShortArray(640)

    private val recording = AtomicBoolean(false)
    private var recordThread: Thread? = null

    fun setListen(enabled: Boolean) {
        listenEnabled.set(enabled)
        if (enabled) {
            ensureTrack()
        } else {
            releaseTrack()
        }
    }

    fun isListening(): Boolean = listenEnabled.get()

    fun playG711A(data: ByteArray) {
        if (!listenEnabled.get() || data.isEmpty()) return
        val t = track ?: return
        if (pcmBuf.size < data.size) pcmBuf = ShortArray(data.size)
        for (i in data.indices) {
            pcmBuf[i] = decodeTable[data[i].toInt() and 0xFF]
        }
        try {
            t.write(pcmBuf, 0, data.size, AudioTrack.WRITE_NON_BLOCKING)
        } catch (_: Exception) {}
    }

    @SuppressLint("MissingPermission")
    fun startTalk(onChunk: (ByteArray) -> Unit) {
        if (!recording.compareAndSet(false, true)) return
        recordThread = Thread({
            val minBuf = AudioRecord.getMinBufferSize(
                8000,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT
            ).coerceAtLeast(1280)
            val rec = try {
                AudioRecord(
                    MediaRecorder.AudioSource.VOICE_COMMUNICATION,
                    8000,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT,
                    minBuf
                )
            } catch (_: Exception) {
                recording.set(false)
                return@Thread
            }
            val pcm = ShortArray(320)
            val alaw = ByteArray(320)
            try {
                rec.startRecording()
                while (recording.get()) {
                    val read = rec.read(pcm, 0, pcm.size)
                    if (read > 0) {
                        for (i in 0 until read) {
                            alaw[i] = pcm16ToAlaw(pcm[i].toInt())
                        }
                        onChunk(if (read == alaw.size) alaw.copyOf() else alaw.copyOf(read))
                    }
                }
            } catch (_: Exception) {
            } finally {
                try { rec.stop() } catch (_: Exception) {}
                try { rec.release() } catch (_: Exception) {}
            }
        }, "g711-talk").apply { start() }
    }

    fun stopTalk() {
        recording.set(false)
        recordThread?.interrupt()
        recordThread = null
    }

    fun release() {
        stopTalk()
        listenEnabled.set(false)
        releaseTrack()
    }

    private fun ensureTrack() {
        if (track != null) return
        val minBuf = AudioTrack.getMinBufferSize(
            8000,
            AudioFormat.CHANNEL_OUT_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(1600)
        track = AudioTrack.Builder()
            .setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_MEDIA)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                    .build()
            )
            .setAudioFormat(
                AudioFormat.Builder()
                    .setSampleRate(8000)
                    .setChannelMask(AudioFormat.CHANNEL_OUT_MONO)
                    .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                    .build()
            )
            .setBufferSizeInBytes(minBuf)
            .setTransferMode(AudioTrack.MODE_STREAM)
            .build()
            .apply { play() }
    }

    private fun releaseTrack() {
        try { track?.stop() } catch (_: Exception) {}
        try { track?.release() } catch (_: Exception) {}
        track = null
    }

    private fun pcm16ToAlaw(sampleIn: Int): Byte {
        var sample = sampleIn
        val sign: Int
        if (sample < 0) {
            sample = (-sample).coerceAtMost(32767)
            sign = 0
        } else {
            sign = 0x80
        }
        var exp = 7
        var mask = 0x4000
        while ((sample and mask) == 0 && exp > 0) {
            exp--
            mask = mask shr 1
        }
        val mantissa = (sample shr if (exp == 0) 4 else exp + 3) and 0x0F
        return ((sign or (exp shl 4) or mantissa) xor 0x55).toByte()
    }

    fun generateHonkG711A(): ByteArray {
        val sr = 8000.0
        val pattern = arrayOf(
            0.26 to false,
            0.11 to true,
            0.42 to false
        )
        val total = pattern.sumOf { (dur, _) -> (dur * sr).roundToInt() }
        val out = ByteArray(total)
        var idx = 0
        for ((dur, silent) in pattern) {
            val n = (dur * sr).roundToInt()
            if (silent) {
                for (i in 0 until n) out[idx++] = 0xD5.toByte()
                continue
            }
            val attack = (0.012 * sr).toInt()
            val release = (0.025 * sr).toInt()
            for (i in 0 until n) {
                val t = i / sr
                val base = 0.55 * sin(2 * PI * 400 * t) +
                    0.55 * sin(2 * PI * 500 * t) +
                    0.30 * sin(2 * PI * 800 * t) +
                    0.28 * sin(2 * PI * 1000 * t) +
                    0.20 * sin(2 * PI * 1200 * t) +
                    0.18 * sin(2 * PI * 1500 * t) +
                    0.12 * sin(2 * PI * 2000 * t) +
                    0.08 * sin(2 * PI * 2500 * t)
                val shaped = tanh(base * 1.35)
                val env = when {
                    i < attack -> i.toDouble() / attack
                    i > n - release -> (n - i).toDouble() / release
                    else -> 1.0
                }
                val s = (shaped * env * 29000.0).roundToInt().coerceIn(-32768, 32767)
                out[idx++] = pcm16ToAlaw(s)
            }
        }
        return out
    }
}
