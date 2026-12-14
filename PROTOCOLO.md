# Engenharia Reversa / Especificação Local — Câmera V360 Pro (`FH8616`)

Documento gerado a partir da inspeção local da câmera na LAN (`192.168.3.189`) e validação direta do protocolo **PPCS / CloudBirds (`com.dayunlinks.cloudbirds`)**.

---

## 1. Identificação do Dispositivo (Coletada Diretamente da Câmera)

| Campo | Valor |
| --- | --- |
| **App oficial** | V360 Pro (`com.dayunlinks.cloudbirds` — Shenzhen Qianniao / Dayun Links) |
| **IP Local** | `192.168.3.189` |
| **MAC Address** | `34-a6-ef-78-e3-93` (OUI: Shenzhen Phaten Tech. LTD) |
| **DID (PPCS Device ID)** | `CFETA-521855-ZNVMX` (`prefix="CFETA"`, `serial=521855 / 0x0007f67f`, `check="ZNVMX"`) |
| **Modelo / Fabricante (`0x0331`)** | `model="YG"`, `vendor="FH8616"` (Fullhan FH8616) |
| **Firmware (`0x0331`)** | `V30904.1.107.20240422` (`v1=30904`, `v2=1`, `v3=107`, `version=20240422`) |
| **Recursos reportados** | H.264 (`1280×720`), áudio bidirecional G.711A (`codec_id=82`), download habilitado |

---

## 2. Serviços e Portas Descobertos na LAN (`192.168.3.189`)

1. **UDP `32108` → UDP dinâmico (Protocolo PPCS LAN-Direct — Validado 100% Local)**
   - **Sem dependência de nuvem** na mesma rede Wi-Fi/LAN.
   - Permite **vídeo ao vivo (720p H.264)**, **áudio bidirecional (G.711A)**, **controle PTZ (movimento)**, **volume**, **informações do dispositivo** e **configurações**.
2. **TCP `8554` — `YGTek RTSP Server 2.0` (Validado)**
   - Métodos: `OPTIONS, DESCRIBE, SETUP, PLAY, PAUSE, TEARDOWN, GET_PARAMETER, SET_PARAMETER`
   - Autenticação: `Digest realm="ygtechnologyshanghai"`
   - Caminhos padrão da família YGTek/FH86xx:
     - `rtsp://192.168.3.189:8554/profile0` (stream principal)
     - `rtsp://192.168.3.189:8554/profile1` (substream)
3. **TCP `23` — Telnet aberto**
   - ⚠️ **Nota de segurança:** a câmera mantém a porta `23` aberta na LAN; recomenda-se isolar a câmera em rede/VLAN separada ou bloquear acesso externo no roteador.

---

## 3. Protocolo PPCS 100% Local (Sem Nuvem e Sem `libPPCS_API.so`)

Todos os testes abaixo foram **validados ao vivo** contra `192.168.3.189` usando apenas UDP em Python padrão.

### 3.1 Handshake de Descoberta e Sessão LAN (Camada Transporte `0xF1`)

1. **Descoberta LAN (`LAN_SEARCH`, `0x30`):**
   - Enviar `f1 30 00 00` via UDP broadcast para `192.168.3.255:32108` (bind na interface Wi-Fi local).
2. **Resposta da Câmera (`PUNCH_PKT`, `0x41`):**
   - A câmera responde de uma porta UDP efêmera (ex.: `192.168.3.189:<cam_port>`) com 24 bytes:
     - `f1 41 00 14` + `20 bytes DID` (`8B prefixo` + `4B serial big-endian` + `8B check`).
3. **Abertura de Sessão (`P2P_RDY`, `0x42`):**
   - Enviar `f1 42 00 14` + `<20 bytes DID>` diretamente para `('192.168.3.189', cam_port)`.
   - Enviar keepalive `ALIVE` (`f1 e0 00 00`); a câmera responde `ALIVE_ACK` (`f1 e1 00 00`).
4. **Keepalive e Encerramento:**
   - Sempre que a câmera enviar `ALIVE` (`f1 e0 00 00`), responder `ALIVE_ACK` (`f1 e1 00 00`).
   - Ao encerrar a sessão, enviar `CLOSE` (`f1 f0 00 00`).

### 3.2 Transporte Confiável de Dados (`DRW` / `DRW_ACK`)

- **Envio (`DRW`, `0xD0`):**
  ```text
  [0xF1][0xD0][len: uint16 BE][0xD1][channel: uint8][seq: uint16 BE][payload...]
  ```
  - `len = 4 + len(payload)`
- **Confirmação (`DRW_ACK`, `0xD1`):**
  ```text
  [0xF1][0xD1][0x00 0x06][0xD1][channel: uint8][count=1: uint16 BE][seq: uint16 BE]
  ```
- **Canais PPCS usados pelo V360 Pro:**
  - **Canal `0`**: Comandos e respostas (Login, DeviceInfo, PTZ, Live Start/Stop, Configs)
  - **Canal `1`**: Áudio de fala (microfone cliente → alto-falante da câmera)
  - **Canal `2`**: Stream ao vivo (frames H.264 de vídeo + frames G.711A de áudio)

---

## 4. Camada de Aplicação V360 Pro (`0x76768888`)

### 4.1 Cabeçalho de Comando (24 bytes, little-endian, Canal `0`)

```text
struct.pack("<IIIIII", 0x76768888, len(payload), command_id, 0, 0, 0) + payload
```

### 4.2 Comandos Mapeados

| Comando | ID (Hex) | Status no teste local |
| --- | --- | --- |
| `COMMAND_LOGIN` | `0x0010` | ✅ Validado (`ret=1`, retornou `token`) |
| `COMMAND_GET_DEVICE_INFO` | `0x0330` (resp `0x0331`) | ✅ Validado (`YG`, `FH8616`, `V30904.1.107.20240422`) |
| `COMMAND_LIVE_START` | `0x0001` (resp `0x0002`) | ✅ Validado (`H.264`, `1280×720`, `G.711A`, `result=0`) |
| `COMMAND_LIVE_STOP` | `0x0003` | ✅ Validado |
| `COMMAND_AUDIO_START` / `STOP` | `0x0004` / `0x0005` | Mapeado (áudio da câmera) |
| `COMMAND_SPEAKER_START` / `STOP` | `0x0006` / `0x0007` | Mapeado (interfone / falar na câmera) |
| `COMMAND_PTZ` | `0x1001` | Mapeado (`STOP=0, UP=1, DOWN=2, LEFT=3, RIGHT=6`, diagonais `4,5,7,8`) |
| `COMMAND_SET_POSITION` / `ORIGIN` | `0x1008` / `0x100E` | Mapeado |
| `COMMAND_SET_VOLUME` | `0x811A` | Mapeado |
| `COMMAND_SET_MOTION_DETECT` | `0x0324` | Mapeado |
| `COMMAND_SET_RECORD_MODE` | `0x0310` | Mapeado |
| `COMMAND_SET_TIMEZONE` | `0x0473` | Mapeado |

### 4.3 Cabeçalho de Mídia Ao Vivo (32 bytes, little-endian, Canal `2`)

Recebido fragmentado em pacotes `DRW` de até 1024 bytes no canal `2`:

```text
flag, length, pts, frame_type, frame_count, online_count, codec_id, reserved(4B)
```
- No teste ao vivo:
  - `flag = 428213528` (`0x19860518`, `START_FRAME_FLAG`)
  - `length = 72328` bytes (I-frame H.264)
  - `frame_type = 1` (`VFRAME_H264_I`)
  - `codec_id = 3` (H.264)

---

## 5. Próximos Passos para Construir o Clone Enxuto

1. **Validar decodificação dos frames H.264 no Canal `2`** (verificar se o bitstream após o header de 32 bytes é H.264 Annex-B puro ou possui ofuscação simples no cabeçalho NAL).
2. **Construir o cliente enxuto** (100% local, sem anúncios e sem nuvem):
   - **Backend Python** (protocolo PPCS nativo em UDP puro + reassembly dos pacotes `DRW` + remux/stream via WebSocket/MJPEG/HLS ou WebRTC/MSE).
   - **Frontend leve** (página web/PWA responsiva para PC e celular com vídeo ao vivo, botões PTZ, áudio e status da câmera — ou app desktop leve).
