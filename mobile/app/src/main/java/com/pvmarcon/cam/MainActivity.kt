package com.pvmarcon.cam

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.graphics.drawable.GradientDrawable
import android.net.wifi.WifiManager
import android.os.Bundle
import android.view.MotionEvent
import android.view.SurfaceHolder
import android.view.SurfaceView
import android.view.View
import android.view.WindowManager
import android.widget.LinearLayout
import android.widget.TextView
import androidx.appcompat.app.AppCompatActivity
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import com.pvmarcon.cam.media.G711Audio
import com.pvmarcon.cam.media.H264Decoder
import com.pvmarcon.cam.ppcs.PpcsClient
import com.pvmarcon.cam.ppcs.PpcsProtocol
import java.util.Locale

class MainActivity : AppCompatActivity(), SurfaceHolder.Callback, PpcsClient.Listener {

    private lateinit var videoContainer: View
    private lateinit var surfaceView: SurfaceView
    private var videoWidth = 1280
    private var videoHeight = 720
    private lateinit var statusDot: View
    private lateinit var tvTelemetry: TextView
    private lateinit var tvOverlayStatus: TextView
    private lateinit var tvHudBadge: TextView
    private lateinit var tvDeviceFooter: TextView
    private lateinit var btnListen: TextView
    private lateinit var btnTalk: TextView
    private lateinit var controlsDock: LinearLayout

    private val decoder = H264Decoder()
    private val audio = G711Audio()
    private lateinit var ppcs: PpcsClient
    private var multicastLock: WifiManager.MulticastLock? = null

    private var lastIp = ""
    private var lastDid = ""
    private var lastFw = ""

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        setContentView(R.layout.activity_main)

        videoContainer = findViewById(R.id.videoContainer)
        surfaceView = findViewById(R.id.surfaceView)
        videoContainer.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ ->
            adjustSurfaceAspectRatio()
        }
        statusDot = findViewById(R.id.statusDot)
        tvTelemetry = findViewById(R.id.tvTelemetry)
        tvOverlayStatus = findViewById(R.id.tvOverlayStatus)
        tvHudBadge = findViewById(R.id.tvHudBadge)
        tvDeviceFooter = findViewById(R.id.tvDeviceFooter)
        btnListen = findViewById(R.id.btnListen)
        btnTalk = findViewById(R.id.btnTalk)
        controlsDock = findViewById(R.id.controlsDock)

        surfaceView.holder.addCallback(this)
        ppcs = PpcsClient(applicationContext, this)

        setupControls()
        applyOrientationLayout(resources.configuration.orientation)
    }

    @SuppressLint("ClickableViewAccessibility")
    private fun setupControls() {
        findViewById<View>(R.id.btnReconnect).setOnClickListener {
            tvOverlayStatus.visibility = View.VISIBLE
            tvOverlayStatus.text = "Reconectando…"
            ppcs.reconnect()
        }

        btnListen.setOnClickListener {
            val next = !audio.isListening()
            audio.setListen(next)
            btnListen.isSelected = next
            btnListen.text = if (next) "Ouvindo" else "Ouvir"
        }

        btnTalk.setOnTouchListener { v, event ->
            when (event.action) {
                MotionEvent.ACTION_DOWN -> {
                    if (ContextCompat.checkSelfPermission(this, Manifest.permission.RECORD_AUDIO)
                        != PackageManager.PERMISSION_GRANTED
                    ) {
                        ActivityCompat.requestPermissions(this, arrayOf(Manifest.permission.RECORD_AUDIO), 101)
                        return@setOnTouchListener true
                    }
                    v.isPressed = true
                    btnTalk.text = "Falando…"
                    ppcs.setTalk(true)
                    audio.startTalk { chunk -> ppcs.sendTalkG711A(chunk) }
                    true
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    v.isPressed = false
                    btnTalk.text = "Segure p/ falar"
                    audio.stopTalk()
                    ppcs.setTalk(false)
                    true
                }
                else -> false
            }
        }

        val ptzMap = mapOf(
            R.id.btnUp to PpcsProtocol.DIR_UP,
            R.id.btnDown to PpcsProtocol.DIR_DOWN,
            R.id.btnLeft to PpcsProtocol.DIR_LEFT,
            R.id.btnRight to PpcsProtocol.DIR_RIGHT,
            R.id.btnUpLeft to PpcsProtocol.DIR_UP_LEFT,
            R.id.btnUpRight to PpcsProtocol.DIR_UP_RIGHT,
            R.id.btnDownLeft to PpcsProtocol.DIR_DOWN_LEFT,
            R.id.btnDownRight to PpcsProtocol.DIR_DOWN_RIGHT
        )
        for ((viewId, dir) in ptzMap) {
            findViewById<View>(viewId).setOnTouchListener { v, event ->
                when (event.action) {
                    MotionEvent.ACTION_DOWN -> {
                        v.isPressed = true
                        ppcs.sendPtz(dir)
                        true
                    }
                    MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                        v.isPressed = false
                        ppcs.sendPtz(PpcsProtocol.DIR_STOP)
                        true
                    }
                    else -> false
                }
            }
        }

        findViewById<View>(R.id.btnOrigin).setOnClickListener {
            ppcs.sendOrigin()
        }

        val honkData = audio.generateHonkG711A()
        findViewById<View>(R.id.btnHonk).setOnClickListener {
            ppcs.playG711A(honkData)
        }
    }

    override fun onStart() {
        super.onStart()
        acquireMulticastLock()
        ppcs.start()
    }

    override fun onStop() {
        super.onStop()
        audio.stopTalk()
        ppcs.stop()
        releaseMulticastLock()
    }

    override fun onDestroy() {
        super.onDestroy()
        audio.release()
        decoder.release()
    }

    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        applyOrientationLayout(newConfig.orientation)
    }

    private fun applyOrientationLayout(orientation: Int) {
        controlsDock.visibility =
            if (orientation == Configuration.ORIENTATION_LANDSCAPE) View.GONE else View.VISIBLE
    }

    private fun acquireMulticastLock() {
        try {
            val wm = applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager ?: return
            if (multicastLock == null) {
                multicastLock = wm.createMulticastLock("cam-ppcs").apply { setReferenceCounted(false) }
            }
            multicastLock?.acquire()
        } catch (_: Exception) {}
    }

    private fun releaseMulticastLock() {
        try {
            if (multicastLock?.isHeld == true) multicastLock?.release()
        } catch (_: Exception) {}
    }

    // SurfaceHolder.Callback
    override fun surfaceCreated(holder: SurfaceHolder) {
        decoder.setSurface(holder.surface)
    }

    override fun surfaceChanged(holder: SurfaceHolder, format: Int, width: Int, height: Int) {
        decoder.setSurface(holder.surface)
    }

    override fun surfaceDestroyed(holder: SurfaceHolder) {
        decoder.setSurface(null)
    }

    // PpcsClient.Listener
    override fun onStateChanged(state: String, detail: String) {
        runOnUiThread {
            val dotBg = statusDot.background as? GradientDrawable
            when (state) {
                "streaming" -> {
                    dotBg?.setColor(ContextCompat.getColor(this, R.color.green))
                    tvOverlayStatus.visibility = View.GONE
                }
                "offline" -> {
                    dotBg?.setColor(ContextCompat.getColor(this, R.color.amber))
                    tvOverlayStatus.visibility = View.VISIBLE
                    tvOverlayStatus.text = detail.ifEmpty { "Offline · reconectando…" }
                }
                else -> {
                    dotBg?.setColor(ContextCompat.getColor(this, R.color.amber))
                    tvOverlayStatus.visibility = View.VISIBLE
                    tvOverlayStatus.text = detail.ifEmpty { "Conectando…" }
                }
            }
        }
    }

    override fun onConnected(ip: String, port: Int, did: String) {
        lastIp = "$ip:$port"
        lastDid = did
        updateFooter()
    }

    override fun onDeviceInfo(info: PpcsProtocol.DeviceInfo) {
        lastFw = "${info.vendor} · ${info.firmware}"
        updateFooter()
    }

    override fun onStreamStarted(width: Int, height: Int) {
        if (width > 0 && height > 0) {
            videoWidth = width
            videoHeight = height
        }
        decoder.setVideoSize(width, height)
        runOnUiThread {
            tvHudBadge.text = "LAN DIRECT · H.264 · ${width}×${height}"
            adjustSurfaceAspectRatio()
        }
    }

    private fun adjustSurfaceAspectRatio() {
        val cw = videoContainer.width
        val ch = videoContainer.height
        if (cw <= 0 || ch <= 0 || videoWidth <= 0 || videoHeight <= 0) return
        val videoRatio = videoWidth.toFloat() / videoHeight.toFloat()
        val containerRatio = cw.toFloat() / ch.toFloat()
        val lp = surfaceView.layoutParams
        if (containerRatio > videoRatio) {
            lp.height = ch
            lp.width = (ch * videoRatio).toInt()
        } else {
            lp.width = cw
            lp.height = (cw / videoRatio).toInt()
        }
        surfaceView.layoutParams = lp
    }

    override fun onVideoFrame(data: ByteArray, pts: Int, isKeyframe: Boolean) {
        decoder.decode(data, pts, isKeyframe)
    }

    override fun onAudioFrame(g711a: ByteArray) {
        audio.playG711A(g711a)
    }

    override fun onStats(fps: Float, kbps: Int) {
        runOnUiThread {
            tvTelemetry.text = String.format(Locale.US, "%.1f fps · %d kbps", fps, kbps)
        }
    }

    private fun updateFooter() {
        runOnUiThread {
            val parts = listOf(lastIp, lastDid, lastFw).filter { it.isNotBlank() }
            tvDeviceFooter.text = parts.joinToString("  ·  ")
        }
    }
}
