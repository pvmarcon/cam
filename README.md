# Cam — Cliente Enxuto 100% Local para Câmeras V360 Pro (`FH8616`)

Alternativa ultra-leve, sem anúncios, sem bloat e **sem dependência de nuvem** ao app V360 Pro (`com.dayunlinks.cloudbirds`).
Fala o protocolo **PPCS UDP LAN-direct** diretamente com a câmera na rede Wi-Fi local.

- **Web Daemon em Go (`daemon/`):** binário único (~10 MB), zero FFmpeg, muxer H.264 → fMP4 puro em Go (MSE no navegador), áudio bidirecional G.711A, controle PTZ, atalhos de teclado e interface dark limpa inspirada no **Linear**. Pronto para rodar em container Docker (~10 MB `FROM scratch`).
- **App Android Nativo (`mobile/`):** Kotlin puro + decodificação H.264 acelerada por hardware (`MediaCodec` direto em `SurfaceView`) + UDP PPCS direto na Wi-Fi (não precisa do PC ligado!) + áudio bidirecional `AudioTrack`/`AudioRecord`. APK minificado via R8 (~1.5 MB), gerado automaticamente pelo GitHub Actions.

---

## Download do APK (Android)

Baixe o APK pronto para instalar diretamente na aba **[Releases](https://github.com/pvmarcon/cam/releases/latest)** (`cam-android.apk`) ou nos artefatos da aba **Actions**.

---

## Rodando o Web Daemon (Go / Docker)

### Via Docker Compose (Linux / Raspberry Pi / Home Server)

```bash
docker compose up -d --build
```

Acesse `http://localhost:47831` (ou `http://<IP-DO-SERVIDOR>:47831`).

> **Nota sobre `network_mode: host`:** a descoberta LAN da câmera usa broadcast UDP na porta `32108`. Em servidores Linux, `network_mode: host` permite que o container descubra a câmera automaticamente na rede local. No Windows/macOS (Docker Desktop), prefira rodar o binário Go nativo abaixo.

### Binário Go Nativo (Windows / macOS / Linux)

```bash
cd daemon
go run ./cmd/camd -name "Porta da frente" -addr :47831
```

Flags / Variáveis de ambiente suportadas:

| Flag | Env | Padrão | Descrição |
| --- | --- | --- | --- |
| `-addr` | `CAM_ADDR` | `:47831` | Endereço HTTP do web app |
| `-name` | `CAM_NAME` | `Porta da frente` | Nome exibido na barra superior |
| `-camera-ip` | `CAM_IP` | *(auto)* | Filtra uma câmera específica por IP |
| `-camera-did` | `CAM_DID` | *(auto)* | Filtra uma câmera específica por DID |
| `-bind-ip` | `CAM_BIND_IP` | *(todas)* | Interface IPv4 específica para broadcast |
| `-password` | `CAM_PASSWORD` | `""` | Senha da câmera (se configurada) |

### Atalhos de Teclado (Web App)

- `W` `A` `S` `D` ou setas: mover PTZ (segure)
- `Space`: parar movimento
- `M`: ativar/desativar áudio da câmera
- `T`: segure para falar (interfone — requer `localhost` ou HTTPS)
- `P`: capturar foto (PNG)
- `F`: tela cheia
- `X`: desconectar / conectar câmera (libera recursos mantendo a aba aberta)
- `R`: reconectar sessão PPCS

### Reproduzir Áudio na Câmera via API (emulando microfone)

Pela interface web, basta arrastar ou selecionar qualquer arquivo de áudio (`.mp3`, `.wav`, `.ogg`, `.m4a`, `.flac`, `.webm`) no card **Reproduzir Áudio** — o navegador decodifica e encoda para **G.711A 8kHz mono** e o daemon transmite em tempo real (320 bytes / 40ms) no canal de interfone da câmera.

Também funciona direto via linha de comando com qualquer arquivo `.wav` (sem FFmpeg):

```bash
curl -X POST --data-binary @aviso.wav "http://localhost:47831/api/audio/play?name=aviso.wav"
curl -X POST http://localhost:47831/api/audio/stop
```

---

## Documentação do Protocolo

Veja [PROTOCOLO.md](./PROTOCOLO.md) para detalhes completos do protocolo PPCS LAN-direct (`0xF1`), camada de comandos (`0x76768888`) e formato dos frames H.264 / G.711A.
