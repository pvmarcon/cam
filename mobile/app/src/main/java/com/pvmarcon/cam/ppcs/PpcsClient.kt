package com.pvmarcon.cam.ppcs

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import java.io.ByteArrayOutputStream
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.NetworkInterface
import java.net.SocketTimeoutException
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

class PpcsClient(
    private val appContext: Context,
    private val listener: Listener
) {

    interface Listener {
        fun onStateChanged(state: String, detail: String = "")
        fun onConnected(ip: String, port: Int, did: String)
        fun onDeviceInfo(info: PpcsProtocol.DeviceInfo)
        fun onStreamStarted(width: Int, height: Int)
        fun onVideoFrame(data: ByteArray, pts: Int, isKeyframe: Boolean)
        fun onAudioFrame(g711a: ByteArray)
        fun onStats(fps: Float, kbps: Int)
    }

    private val running = AtomicBoolean(false)
    private val talkActive = AtomicBoolean(false)
    private val talkPts = AtomicInteger(0)

    @Volatile private var socket: DatagramSocket? = null
    @Volatile private var camIp: InetAddress? = null
    @Volatile private var camPort: Int = 0
    private val txLock = Any()
    private val txSeq = IntArray(8)

    private var workerThread: Thread? = null

    fun start() {
        if (!running.compareAndSet(false, true)) return
        workerThread = Thread({ runSupervisor() }, "ppcs-supervisor").apply {
            priority = Thread.MAX_PRIORITY - 1
            start()
        }
    }

    fun stop() {
        running.set(false)
        talkActive.set(false)
        closeSocket()
        workerThread?.interrupt()
        workerThread = null
    }

    fun reconnect() {
        closeSocket()
    }

    fun sendPtz(direction: Int) {
        sendCommand(PpcsProtocol.buildPtzFrame(direction))
    }

    fun sendOrigin() {
        sendCommand(PpcsProtocol.buildOriginFrame())
    }

    fun setTalk(enabled: Boolean) {
        talkActive.set(enabled)
        if (enabled) {
            sendCommand(PpcsProtocol.buildSpeakerStartFrame())
        } else {
            sendCommand(PpcsProtocol.buildSpeakerStopFrame())
        }
    }

    fun sendTalkG711A(g711a: ByteArray) {
        if (!talkActive.get()) return
        val pts = talkPts.addAndGet(40)
        writeChannel(PpcsProtocol.CH_TALK, PpcsProtocol.buildTalkAudioFrame(g711a, pts))
    }

    fun playG711A(g711a: ByteArray) {
        if (g711a.isEmpty() || socket == null) return
        Thread({
            try {
                setTalk(true)
                Thread.sleep(80)
                val chunk = ByteArray(320)
                var off = 0
                while (off < g711a.size && running.get() && socket != null) {
                    val len = minOf(320, g711a.size - off)
                    System.arraycopy(g711a, off, chunk, 0, len)
                    for (i in len until 320) chunk[i] = 0xD5.toByte()
                    sendTalkG711A(chunk)
                    off += 320
                    Thread.sleep(40)
                }
                Thread.sleep(100)
            } catch (_: Exception) {
            } finally {
                setTalk(false)
            }
        }, "ppcs-honk").start()
    }

    private fun sendCommand(frame: ByteArray) {
        writeChannel(PpcsProtocol.CH_COMMAND, frame)
    }

    private fun writeChannel(ch: Byte, data: ByteArray) {
        val s = socket ?: return
        val ip = camIp ?: return
        val port = camPort
        if (port <= 0) return

        synchronized(txLock) {
            var off = 0
            while (off < data.size) {
                val chunkLen = minOf(1024, data.size - off)
                val seq = txSeq[ch.toInt()] and 0xFFFF
                txSeq[ch.toInt()] = (seq + 1) and 0xFFFF
                val pkt = PpcsProtocol.buildDrw(ch, seq, data, off, chunkLen)
                try {
                    s.send(DatagramPacket(pkt, pkt.size, ip, port))
                } catch (_: Exception) {
                    return
                }
                off += chunkLen
            }
        }
    }

    private fun closeSocket() {
        val s = socket
        val ip = camIp
        val port = camPort
        socket = null
        if (s != null) {
            if (ip != null && port > 0) {
                try {
                    s.send(DatagramPacket(PpcsProtocol.CLOSE, PpcsProtocol.CLOSE.size, ip, port))
                } catch (_: Exception) {}
            }
            try { s.close() } catch (_: Exception) {}
        }
    }

    private fun runSupervisor() {
        var backoffMs = 800L
        while (running.get()) {
            try {
                runSingleSession()
                backoffMs = 800L
            } catch (_: InterruptedException) {
                break
            } catch (e: Exception) {
                listener.onStateChanged("offline", e.message ?: "Erro de rede")
            } finally {
                closeSocket()
            }
            if (!running.get()) break
            try {
                Thread.sleep(backoffMs)
            } catch (_: InterruptedException) {
                break
            }
            backoffMs = minOf(backoffMs * 2, 5000L)
        }
    }

    private fun runSingleSession() {
        listener.onStateChanged("discovering", "Localizando câmera na Wi-Fi…")
        val s = DatagramSocket().apply {
            broadcast = true
            receiveBufferSize = 1024 * 1024
            soTimeout = 450
        }
        val wifiNet = findWifiNetwork()
        if (wifiNet != null) {
            try {
                wifiNet.bindSocket(s)
            } catch (_: Exception) {}
        }
        socket = s
        txSeq.fill(0)

        val broadcasts = getBroadcastAddresses(wifiNet)
        val rxBuf = ByteArray(4096)
        val rxPkt = DatagramPacket(rxBuf, rxBuf.size)

        var did: PpcsProtocol.Did? = null
        val discoverDeadline = System.currentTimeMillis() + 3500L

        while (running.get() && System.currentTimeMillis() < discoverDeadline) {
            for (bcast in broadcasts) {
                try {
                    s.send(DatagramPacket(PpcsProtocol.LAN_SEARCH, PpcsProtocol.LAN_SEARCH.size, bcast, PpcsProtocol.DISCOVERY_PORT))
                } catch (_: Exception) {}
            }
            try {
                rxPkt.length = rxBuf.size
                s.receive(rxPkt)
                if (rxPkt.length >= 24 && rxBuf[0] == PpcsProtocol.MAGIC_TRANSPORT && rxBuf[1] == PpcsProtocol.PKT_PUNCH) {
                    did = PpcsProtocol.parseDid(rxBuf, 4)
                    camIp = rxPkt.address
                    camPort = rxPkt.port
                    break
                }
            } catch (_: SocketTimeoutException) {
                // retry broadcast
            }
        }

        val foundDid = did ?: throw IllegalStateException("Câmera não encontrada na rede Wi-Fi")
        val ip = camIp ?: throw IllegalStateException("IP inválido")
        val port = camPort

        listener.onConnected(ip.hostAddress ?: "", port, foundDid.toString())
        listener.onStateChanged("handshaking", "Conectando ${ip.hostAddress}…")

        // Send P2P_RDY (0x42) + ALIVE (0xE0) + LOGIN
        val rdy = PpcsProtocol.buildP2PRdy(foundDid.raw)
        s.send(DatagramPacket(rdy, rdy.size, ip, port))
        s.send(DatagramPacket(PpcsProtocol.ALIVE, PpcsProtocol.ALIVE.size, ip, port))
        sendCommand(PpcsProtocol.buildLoginFrame())

        val cmdAsm = SeqAssembler(isLive = false)
        val liveAsm = SeqAssembler(isLive = true)
        val cmdStream = ByteArrayOutputStream(2048)
        val liveStream = ByteArrayOutputStream(131072)

        var lastRxMs = System.currentTimeMillis()
        var lastAliveMs = lastRxMs
        var lastStatMs = lastRxMs
        var frameCount = 0
        var byteCount = 0

        s.soTimeout = 500

        while (running.get() && socket === s) {
            val now = System.currentTimeMillis()
            if (now - lastAliveMs >= 1500L) {
                lastAliveMs = now
                s.send(DatagramPacket(PpcsProtocol.ALIVE, PpcsProtocol.ALIVE.size, ip, port))
            }
            if (now - lastRxMs >= 8000L) {
                throw IllegalStateException("Timeout da câmera")
            }
            if (now - lastStatMs >= 1000L) {
                val dt = (now - lastStatMs) / 1000f
                val fps = frameCount / dt
                val kbps = ((byteCount * 8f) / dt / 1000f).toInt()
                listener.onStats(fps, kbps)
                frameCount = 0
                byteCount = 0
                lastStatMs = now
            }

            try {
                rxPkt.length = rxBuf.size
                s.receive(rxPkt)
            } catch (_: SocketTimeoutException) {
                val flushed = liveAsm.flushStalled()
                for (chunk in flushed) {
                    val stats = processLiveBytes(liveStream, chunk)
                    frameCount += stats.first
                    byteCount += stats.second
                }
                continue
            }

            val n = rxPkt.length
            if (n < 4 || rxBuf[0] != PpcsProtocol.MAGIC_TRANSPORT) continue
            lastRxMs = System.currentTimeMillis()

            when (rxBuf[1]) {
                PpcsProtocol.PKT_ALIVE -> {
                    s.send(DatagramPacket(PpcsProtocol.ALIVE_ACK, PpcsProtocol.ALIVE_ACK.size, ip, port))
                }
                PpcsProtocol.PKT_CLOSE -> return
                PpcsProtocol.PKT_DRW -> {
                    if (n < 8) continue
                    val ch = rxBuf[5]
                    val seq = ((rxBuf[6].toInt() and 0xFF) shl 8) or (rxBuf[7].toInt() and 0xFF)
                    val ack = PpcsProtocol.buildDrwAck(ch, seq)
                    s.send(DatagramPacket(ack, ack.size, ip, port))
                    val payload = rxBuf.copyOfRange(8, n)
                    when (ch) {
                        PpcsProtocol.CH_COMMAND -> {
                            for (chunk in cmdAsm.push(seq, payload)) {
                                processCommandBytes(cmdStream, chunk)
                            }
                        }
                        PpcsProtocol.CH_LIVE -> {
                            for (chunk in liveAsm.push(seq, payload)) {
                                val stats = processLiveBytes(liveStream, chunk)
                                frameCount += stats.first
                                byteCount += stats.second
                            }
                        }
                    }
                }
            }
        }
    }

    private fun processCommandBytes(acc: ByteArrayOutputStream, chunk: ByteArray) {
        acc.write(chunk)
        var data = acc.toByteArray()
        var pos = 0
        while (data.size - pos >= 24) {
            val magic = ByteBuffer.wrap(data, pos, 4).order(ByteOrder.LITTLE_ENDIAN).int
            if (magic != PpcsProtocol.CMD_CHANNEL_MAGIC) {
                pos++
                continue
            }
            val bb = ByteBuffer.wrap(data, pos, 24).order(ByteOrder.LITTLE_ENDIAN)
            bb.int // magic
            val plen = bb.int
            val cid = bb.int
            if (plen < 0 || plen > 256 * 1024) {
                pos += 4
                continue
            }
            if (data.size - pos < 24 + plen) break
            val payload = data.copyOfRange(pos + 24, pos + 24 + plen)
            pos += 24 + plen
            handleCommandResp(cid, payload)
        }
        acc.reset()
        if (pos < data.size) {
            acc.write(data, pos, data.size - pos)
        }
    }

    private fun handleCommandResp(cid: Int, payload: ByteArray) {
        when (cid) {
            PpcsProtocol.CMD_LOGIN -> {
                sendCommand(PpcsProtocol.buildGetDeviceInfoFrame())
                sendCommand(PpcsProtocol.buildLiveStartFrame())
                sendCommand(PpcsProtocol.buildAudioStartFrame())
            }
            PpcsProtocol.CMD_DEVICE_INFO_RESP -> {
                PpcsProtocol.parseDeviceInfo(payload)?.let { listener.onDeviceInfo(it) }
            }
            PpcsProtocol.CMD_LIVE_START_RESP -> {
                if (payload.size >= 20) {
                    val bb = ByteBuffer.wrap(payload).order(ByteOrder.LITTLE_ENDIAN)
                    val off = if (payload.size >= 28 && bb.getInt(0) == 0 && bb.getInt(4) > 0) 4 else 0
                    val w = bb.getInt(off + 4)
                    val h = bb.getInt(off + 8)
                    listener.onStreamStarted(w, h)
                    listener.onStateChanged("streaming", "${w}×${h} LAN Direct")
                }
            }
        }
    }

    private fun processLiveBytes(acc: ByteArrayOutputStream, chunk: ByteArray): Pair<Int, Int> {
        acc.write(chunk)
        var data = acc.toByteArray()
        if (data.size > 3 * 1024 * 1024) {
            data = data.copyOfRange(data.size - 128 * 1024, data.size)
        }

        var pos = 0
        var frames = 0
        var bytes = 0

        while (data.size - pos >= 32) {
            val flag = ByteBuffer.wrap(data, pos, 4).order(ByteOrder.LITTLE_ENDIAN).int
            if (!PpcsProtocol.isValidLiveFlag(flag)) {
                val next = findNextFlag(data, pos + 1)
                if (next < 0) {
                    pos = maxOf(pos, data.size - 3)
                    break
                }
                pos = next
                if (data.size - pos < 32) break
            }
            val hdr = PpcsProtocol.parseLiveAVHeader(data, pos)
            if (hdr.length <= 0 || hdr.length > 2 * 1024 * 1024) {
                pos += 4
                continue
            }
            if (data.size - pos < 32 + hdr.length) break

            val payload = data.copyOfRange(pos + 32, pos + 32 + hdr.length)
            pos += 32 + hdr.length
            bytes += hdr.length

            if (hdr.isVideo) {
                frames++
                listener.onVideoFrame(payload, hdr.pts, hdr.isKeyframe)
            } else if (hdr.isAudio) {
                listener.onAudioFrame(payload)
            }
        }

        acc.reset()
        if (pos < data.size) {
            acc.write(data, pos, data.size - pos)
        }
        return frames to bytes
    }

    private fun findNextFlag(data: ByteArray, from: Int): Int {
        var i = from
        val limit = data.size - 4
        while (i <= limit) {
            // Fast check: all V360 flags have 0x86 0x19 at bytes [2..3] (or 0xFF 0x20 for END)
            val b2 = data[i + 2]
            val b3 = data[i + 3]
            if ((b2 == 0x86.toByte() && b3 == 0x19.toByte()) || (b2 == 0xFF.toByte() && b3 == 0x20.toByte())) {
                val f = ByteBuffer.wrap(data, i, 4).order(ByteOrder.LITTLE_ENDIAN).int
                if (PpcsProtocol.isValidLiveFlag(f)) return i
            }
            i++
        }
        return -1
    }

    private fun findWifiNetwork(): Network? {
        return try {
            val cm = appContext.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return null
            @Suppress("DEPRECATION")
            for (net in cm.allNetworks) {
                val caps = cm.getNetworkCapabilities(net) ?: continue
                if (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) {
                    return net
                }
            }
            null
        } catch (_: Exception) {
            null
        }
    }

    private fun getBroadcastAddresses(wifiNet: Network?): List<InetAddress> {
        val result = LinkedHashSet<InetAddress>()
        // 1. Derive subnet broadcast from Android ConnectivityManager LinkProperties (reliable on Android 11+).
        if (wifiNet != null) {
            try {
                val cm = appContext.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                val lp = cm?.getLinkProperties(wifiNet)
                if (lp != null) {
                    for (la in lp.linkAddresses) {
                        val addr = la.address
                        if (addr is Inet4Address && !addr.isLoopbackAddress) {
                            val prefix = la.prefixLength
                            val ipInt = ByteBuffer.wrap(addr.address).int
                            val mask = if (prefix <= 0) 0 else (-1 shl (32 - prefix))
                            val bcastInt = ipInt or mask.inv()
                            val bcastBytes = ByteBuffer.allocate(4).putInt(bcastInt).array()
                            result.add(InetAddress.getByAddress(bcastBytes))
                        }
                    }
                }
            } catch (_: Exception) {}
        }
        // 2. Also scan NetworkInterfaces.
        try {
            val ifaces = NetworkInterface.getNetworkInterfaces()
            while (ifaces.hasMoreElements()) {
                val iface = ifaces.nextElement()
                if (!iface.isUp || iface.isLoopback) continue
                for (ia in iface.interfaceAddresses) {
                    val bcast = ia.broadcast
                    if (bcast is Inet4Address) {
                        result.add(bcast)
                    }
                }
            }
        } catch (_: Exception) {}
        try {
            result.add(InetAddress.getByName("255.255.255.255"))
        } catch (_: Exception) {}
        return result.toList()
    }

    private class SeqAssembler(private val isLive: Boolean) {
        private var initialized = false
        private var nextSeq = 0
        private val pending = HashMap<Int, ByteArray>(64)
        private var waitSinceMs = 0L

        private fun diff(a: Int, b: Int): Int = ((a - b).toShort()).toInt()

        fun push(seq: Int, payload: ByteArray): List<ByteArray> {
            if (!initialized) {
                initialized = true
                nextSeq = seq
            }
            val d = diff(seq, nextSeq)
            if (d < 0) return emptyList()

            val out = ArrayList<ByteArray>(4)
            if (d == 0) {
                out.add(payload)
                nextSeq = (nextSeq + 1) and 0xFFFF
                waitSinceMs = 0L
                drain(out)
                if (pending.isNotEmpty()) waitSinceMs = System.currentTimeMillis()
            } else {
                pending[seq] = payload
                if (waitSinceMs == 0L) waitSinceMs = System.currentTimeMillis()
                if (isLive && (pending.size > 48 || System.currentTimeMillis() - waitSinceMs > 180L)) {
                    skipGap()
                    drain(out)
                }
            }
            return out
        }

        fun flushStalled(): List<ByteArray> {
            if (!isLive || pending.isEmpty() || System.currentTimeMillis() - waitSinceMs < 250L) {
                return emptyList()
            }
            val out = ArrayList<ByteArray>(4)
            skipGap()
            drain(out)
            return out
        }

        private fun skipGap() {
            var bestSeq = nextSeq
            var bestDiff = Int.MAX_VALUE
            for (k in pending.keys) {
                val d = diff(k, nextSeq)
                if (d in 1 until bestDiff) {
                    bestDiff = d
                    bestSeq = k
                }
            }
            if (bestDiff != Int.MAX_VALUE) {
                nextSeq = bestSeq
                waitSinceMs = System.currentTimeMillis()
            }
        }

        private fun drain(out: MutableList<ByteArray>) {
            while (true) {
                val p = pending.remove(nextSeq) ?: break
                out.add(p)
                nextSeq = (nextSeq + 1) and 0xFFFF
            }
        }
    }
}
