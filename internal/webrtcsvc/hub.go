package webrtcsvc

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"web_test/internal/capture"
)

var ErrNormalClosure = errors.New("normal websocket closure")

type Config struct {
	RTPListenAddress string
	ICEServers       []string
	WSOriginPatterns []string
	WSAllowAllOrigins bool
	Logger           *log.Logger
	OnPlay           func(capture.StartRequest) error
	OnStop           func() error
}

type SignalMessage struct {
	Type        string                   `json:"type"`
	SDP         string                   `json:"sdp,omitempty"`
	Candidate   *webrtc.ICECandidateInit `json:"candidate,omitempty"`
	Device      string                   `json:"device,omitempty"`
	Mode        string                   `json:"mode,omitempty"`
	Width       int                      `json:"width,omitempty"`
	Height      int                      `json:"height,omitempty"`
	FPS         int                      `json:"fps,omitempty"`
	BitrateKbps int                      `json:"bitrateKbps,omitempty"`
	Message     string                   `json:"message,omitempty"`
}

type Hub struct {
	api    *webrtc.API
	cfg    Config
	conn   *net.UDPConn
	logger *log.Logger

	mu             sync.RWMutex
	peers          map[string]*peerSession
	seq            atomic.Uint64
	started        chan struct{}
	rtpPackets     atomic.Uint64
	lastRTPLogUnix atomic.Int64
}

type peerSession struct {
	id                string
	pc                *webrtc.PeerConnection
	track             *webrtc.TrackLocalStaticRTP
	pendingCandidates []webrtc.ICECandidateInit
	writeMu           sync.Mutex
}

func NewHub(cfg Config) (*Hub, error) {
	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}

	api := webrtc.NewAPI(webrtc.WithMediaEngine(mediaEngine))

	addr, err := net.ResolveUDPAddr("udp", cfg.RTPListenAddress)
	if err != nil {
		return nil, err
	}

	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}

	h := &Hub{
		api:     api,
		cfg:     cfg,
		conn:    conn,
		logger:  cfg.Logger,
		peers:   make(map[string]*peerSession),
		started: make(chan struct{}),
	}

	go h.fanoutRTP()
	close(h.started)
	return h, nil
}

func (h *Hub) HandleWS(w http.ResponseWriter, r *http.Request) error {
	<-h.started

	acceptOptions := &websocket.AcceptOptions{
		OriginPatterns: h.cfg.WSOriginPatterns,
	}
	if h.cfg.WSAllowAllOrigins {
		acceptOptions.InsecureSkipVerify = true
	}

	conn, err := websocket.Accept(w, r, acceptOptions)
	if err != nil {
		if h.logger != nil {
			h.logger.Printf("websocket accept failed: remote=%s host=%s origin=%s err=%v", r.RemoteAddr, r.Host, r.Header.Get("Origin"), err)
		}
		return err
	}
	defer conn.CloseNow()

	peerID := h.nextPeerID()
	session := &peerSession{id: peerID}

	ctx := r.Context()
	for {
		var msg SignalMessage
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				h.removePeer(session)
				return ErrNormalClosure
			}
			h.removePeer(session)
			return err
		}

		switch msg.Type {
		case "play":
			req := capture.StartRequest{
				Device:      msg.Device,
				Mode:        msg.Mode,
				Width:       msg.Width,
				Height:      msg.Height,
				FPS:         msg.FPS,
				BitrateKbps: msg.BitrateKbps,
			}
			if h.cfg.OnPlay != nil {
				if err := h.cfg.OnPlay(req); err != nil {
					_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
					continue
				}
			}
			_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "state", Message: "采集已启动，等待 WebRTC 协商"})
		case "offer":
			if err := h.resetPeer(session, ctx, conn); err != nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
				continue
			}

			offerSDP, err := decodeMaybeBase64SDP(msg.SDP)
			if err != nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: "invalid offer sdp: " + err.Error()})
				continue
			}
			if h.logger != nil {
				h.logger.Printf("peer=%s decoded offer sdp len=%d preview=%q", session.id, len(offerSDP), previewText(offerSDP, 120))
			}

			if err := session.pc.SetRemoteDescription(webrtc.SessionDescription{
				Type: webrtc.SDPTypeOffer,
				SDP:  offerSDP,
			}); err != nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
				continue
			}

			answer, err := session.pc.CreateAnswer(nil)
			if err != nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
				continue
			}

			gatherComplete := webrtc.GatheringCompletePromise(session.pc)
			if err := session.pc.SetLocalDescription(answer); err != nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
				continue
			}
			<-gatherComplete

			if session.pc.LocalDescription() == nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: "local description missing"})
				continue
			}

			for _, candidate := range session.pendingCandidates {
				if err := session.pc.AddICECandidate(candidate); err != nil {
					_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
				}
			}
			session.pendingCandidates = nil

			_ = h.writeJSON(ctx, conn, session, SignalMessage{
				Type: "answer",
				SDP:  encodeSDPBase64(session.pc.LocalDescription().SDP),
			})
		case "ice-candidate":
			if session.pc == nil || msg.Candidate == nil {
				continue
			}
			if session.pc.RemoteDescription() == nil {
				session.pendingCandidates = append(session.pendingCandidates, *msg.Candidate)
				continue
			}
			if err := session.pc.AddICECandidate(*msg.Candidate); err != nil {
				_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
			}
		case "stop":
			if h.cfg.OnStop != nil {
				if err := h.cfg.OnStop(); err != nil {
					_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: err.Error()})
					continue
				}
			}
			h.removePeer(session)
			_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "state", Message: "流已停止"})
		default:
			_ = h.writeJSON(ctx, conn, session, SignalMessage{Type: "error", Message: "unknown signal type"})
		}
	}
}

func (h *Hub) resetPeer(session *peerSession, ctx context.Context, conn *websocket.Conn) error {
	h.removePeer(session)

	pc, err := h.api.NewPeerConnection(webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{{URLs: h.cfg.ICEServers}},
	})
	if err != nil {
		return err
	}

	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}, "camera", "usb-camera")
	if err != nil {
		_ = pc.Close()
		return err
	}

	sender, err := pc.AddTrack(track)
	if err != nil {
		_ = pc.Close()
		return err
	}

	go func() {
		rtcpBuf := make([]byte, 1500)
		for {
			if _, _, readErr := sender.Read(rtcpBuf); readErr != nil {
				return
			}
		}
	}()

	pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			return
		}
		_ = h.writeJSON(ctx, conn, session, SignalMessage{
			Type:      "ice-candidate",
			Candidate: ptr(candidate.ToJSON()),
		})
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if h.logger != nil {
			h.logger.Printf("peer=%s state=%s", session.id, state.String())
		}
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed || state == webrtc.PeerConnectionStateDisconnected {
			h.removePeer(session)
		}
	})

	session.pc = pc
	session.track = track

	h.mu.Lock()
	h.peers[session.id] = session
	h.mu.Unlock()

	return nil
}

func (h *Hub) removePeer(session *peerSession) {
	if session == nil {
		return
	}

	h.mu.Lock()
	delete(h.peers, session.id)
	h.mu.Unlock()

	pc := session.pc
	session.pc = nil
	session.track = nil
	session.pendingCandidates = nil

	if pc != nil {
		_ = pc.Close()
	}
}

func (h *Hub) fanoutRTP() {
	buf := make([]byte, 1600)
	for {
		n, _, err := h.conn.ReadFromUDP(buf)
		if err != nil {
			if h.logger != nil {
				h.logger.Printf("rtp listener stopped: %v", err)
			}
			return
		}

		var packet rtp.Packet
		if err := packet.Unmarshal(buf[:n]); err != nil {
			if h.logger != nil {
				h.logger.Printf("drop malformed rtp packet: %v", err)
			}
			continue
		}
		h.logRTPPacket(&packet)
		h.broadcast(&packet)
	}
}

func (h *Hub) logRTPPacket(packet *rtp.Packet) {
	count := h.rtpPackets.Add(1)
	now := time.Now().Unix()

	if count == 1 {
		h.lastRTPLogUnix.Store(now)
		if h.logger != nil {
			h.logger.Printf("first rtp packet: pt=%d ssrc=%d seq=%d ts=%d payload=%d marker=%t", packet.PayloadType, packet.SSRC, packet.SequenceNumber, packet.Timestamp, len(packet.Payload), packet.Marker)
		}
		return
	}

	last := h.lastRTPLogUnix.Load()
	if now-last < 2 && count%300 != 0 {
		return
	}
	h.lastRTPLogUnix.Store(now)

	if h.logger != nil {
		h.logger.Printf("rtp flow: packets=%d pt=%d ssrc=%d seq=%d ts=%d payload=%d marker=%t peers=%d", count, packet.PayloadType, packet.SSRC, packet.SequenceNumber, packet.Timestamp, len(packet.Payload), packet.Marker, h.peerCount())
	}
}

func (h *Hub) broadcast(packet *rtp.Packet) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for _, session := range h.peers {
		if session.track == nil {
			continue
		}
		cloned := clonePacket(packet)
		if err := session.track.WriteRTP(cloned); err != nil && h.logger != nil {
			h.logger.Printf("peer=%s write rtp: %v", session.id, err)
		}
	}
}

func (h *Hub) nextPeerID() string {
	return "peer-" + encodeUint(h.seq.Add(1))
}

func (h *Hub) writeJSON(ctx context.Context, conn *websocket.Conn, session *peerSession, msg SignalMessage) error {
	session.writeMu.Lock()
	defer session.writeMu.Unlock()

	return wsjson.Write(ctx, conn, msg)
}

func (h *Hub) peerCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.peers)
}

func encodeUint(v uint64) string {
	return strconv.FormatUint(v, 10)
}

func clonePacket(packet *rtp.Packet) *rtp.Packet {
	payload := make([]byte, len(packet.Payload))
	copy(payload, packet.Payload)

	clone := *packet
	clone.Payload = payload
	return &clone
}

func ptr[T any](value T) *T {
	return &value
}

func decodeMaybeBase64SDP(value string) (string, error) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return "", errors.New("empty sdp")
	}
	if strings.HasPrefix(raw, "v=") {
		return normalizeSDP(raw), nil
	}

	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", err
	}

	sdp := strings.TrimSpace(string(decoded))
	if sdp == "" {
		return "", errors.New("decoded sdp is empty")
	}
	return normalizeSDP(sdp), nil
}

func encodeSDPBase64(value string) string {
	return base64.StdEncoding.EncodeToString([]byte(value))
}

func normalizeSDP(value string) string {
	sdp := strings.TrimSpace(value)
	sdp = strings.TrimPrefix(sdp, "\uFEFF")
	sdp = strings.ReplaceAll(sdp, "\x00", "")
	sdp = strings.ReplaceAll(sdp, "\r\n", "\n")
	sdp = strings.ReplaceAll(sdp, "\r", "\n")

	lines := strings.Split(sdp, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			continue
		}
		out = append(out, line)
	}

	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\r\n") + "\r\n"
}

func previewText(value string, limit int) string {
	if limit <= 0 || value == "" {
		return ""
	}

	if utf8.RuneCountInString(value) <= limit {
		return value
	}

	runes := []rune(value)
	return string(runes[:limit]) + "..."
}
