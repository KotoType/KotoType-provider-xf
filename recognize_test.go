package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestIncrementalReplacement(t *testing.T) {
	segments := make(map[int]string)
	for i, s := range []string{
		`{"data":{"result":{"sn":1,"pgs":"apd","ws":[{"cw":[{"w":"早"}]}]}}}`,
		`{"data":{"result":{"sn":2,"pgs":"rpl","rg":[1,1],"ws":[{"cw":[{"w":"早上好"}]}]}}}`,
		`{"data":{"result":{"sn":3,"pgs":"apd","ws":[{"cw":[{"w":"。"}]}]}}}`,
	} {
		var reply recognitionReply
		if err := json.Unmarshal([]byte(s), &reply); err != nil {
			t.Fatal(err)
		}
		text := mergeReply(segments, reply)
		if i == 2 && text != "早上好。" {
			t.Fatal(text)
		}
	}
}

func TestBusinessNeverMixesModelFamilies(t *testing.T) {
	for _, c := range []struct {
		options Options
		want    string
	}{
		{Options{}, `{"aue":"raw","dwa":"wpgs","ent":"sms16k","vad_enable":false}`},
		{Options{Domain: "medical"}, `{"aue":"raw","dwa":"wpgs","ent":"sms16k","pd":"medical","vad_enable":false}`},
		// Only Mandarin has domains.
		{Options{Language: "henanese16k", Domain: "medical"}, `{"aue":"raw","dwa":"wpgs","ent":"henanese16k","vad_enable":false}`},
		{Options{Language: "ja_jp"}, `{"accent":"mandarin","aue":"raw","domain":"iat","dwa":"wpgs","language":"ja_jp","vad_enable":false}`},
		{Options{EndPause: 1500 * time.Millisecond}, `{"aue":"raw","dwa":"wpgs","ent":"sms16k","eos":1500,"vad_enable":false}`},
	} {
		got, _ := json.Marshal(c.options.business())
		if string(got) != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.options, got, c.want)
		}
	}
}

// fakeService points the client at a local server that runs scripts[i] for
// the i-th connection (the last script repeats) and counts connections.
func fakeService(t *testing.T, scripts ...func(conn *websocket.Conn)) *atomic.Int32 {
	t.Setenv("KOTOTYPE_XF_APP_ID", "TEST_APP")
	t.Setenv("KOTOTYPE_XF_APP_KEY", "TEST_KEY")
	t.Setenv("KOTOTYPE_XF_APP_SECRET", "TEST_SEC")
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		scripts[min(int(connections.Add(1)), len(scripts))-1](conn)
	}))
	real := endpoint
	endpoint = url.URL{Scheme: "ws", Host: server.Listener.Addr().String(), Path: "/v2/iat"}
	t.Cleanup(func() {
		endpoint = real
		server.Close()
	})
	return &connections
}

// say sends one recognition reply; an empty text sends no words.
func say(conn *websocket.Conn, sn int, pgs string, rg []int, rst string, status int, text string) {
	result := map[string]any{"sn": sn, "pgs": pgs, "rg": rg, "rst": rst}
	if text != "" {
		result["ws"] = []any{map[string]any{"cw": []any{map[string]any{"w": text}}}}
	}
	conn.WriteJSON(map[string]any{"code": 0, "message": "success", "data": map[string]any{"status": status, "result": result}})
}

// hear reads client frames up to and including the one with this status and
// returns it.
func hear(conn *websocket.Conn, status float64) map[string]any {
	for {
		var frame map[string]any
		if conn.ReadJSON(&frame) != nil {
			return nil
		}
		if frame["data"].(map[string]any)["status"] == status {
			return frame
		}
	}
}

// speaker is a microphone that delivers count chunks, one every gap.
func speaker(count int, gap time.Duration) Recorder {
	return func(ctx context.Context, send func([]byte) error, ready func()) error {
		ready()
		for range count {
			if err := send(make([]byte, 1280)); err != nil {
				return err
			}
			time.Sleep(gap)
		}
		return nil
	}
}

type update struct {
	text   string
	stable int
}

func collect(updates *[]update) func(string, int) {
	return func(text string, stable int) { *updates = append(*updates, update{text, stable}) }
}

func TestStableFollowsFinalSentences(t *testing.T) {
	fakeService(t, func(conn *websocket.Conn) {
		first := hear(conn, 0)
		if first["business"].(map[string]any)["ent"] != "sms16k" || first["common"] == nil {
			t.Errorf("first frame lacks its head: %v", first)
		}
		say(conn, 1, "apd", nil, "pgs", 0, "你")
		say(conn, 2, "rpl", []int{1, 1}, "rlt", 1, "你好")
		say(conn, 3, "apd", nil, "pgs", 1, "世")
		hear(conn, 2)
		say(conn, 4, "rpl", []int{3, 3}, "rlt", 2, "，世界。")
	})
	var updates []update
	if err := recognize(context.Background(), Options{}, speaker(5, 20*time.Millisecond), collect(&updates), func() {}, 1<<30); err != nil {
		t.Fatal(err)
	}
	want := []update{{"你", 0}, {"你好", 6}, {"你好世", 6}, {"你好，世界。", 18}, {"你好，世界。", 18}}
	if len(updates) != len(want) {
		t.Fatalf("got %v", updates)
	}
	for i := range want {
		if updates[i] != want[i] {
			t.Errorf("update %d = %v, want %v", i, updates[i], want[i])
		}
	}
}

func TestDroppedLinkReconnectsAndKeepsTranscript(t *testing.T) {
	connections := fakeService(t, func(conn *websocket.Conn) {
		hear(conn, 0)
		say(conn, 1, "apd", nil, "pgs", 0, "第一句")
		// Returning drops the TCP connection without a close frame.
	}, func(conn *websocket.Conn) {
		hear(conn, 0)
		say(conn, 1, "apd", nil, "rlt", 0, "第二句")
		hear(conn, 2)
		say(conn, 2, "apd", nil, "rlt", 2, "")
	})
	var updates []update
	if err := recognize(context.Background(), Options{}, speaker(30, 10*time.Millisecond), collect(&updates), func() {}, 1<<30); err != nil {
		t.Fatal(err)
	}
	last := updates[len(updates)-1]
	if last.text != "第一句第二句" || last.stable != len(last.text) || connections.Load() != 2 {
		t.Fatalf("got %v over %d connections", last, connections.Load())
	}
}

func TestSilentConnectionsEndDictation(t *testing.T) {
	connections := fakeService(t, func(conn *websocket.Conn) {
		hear(conn, 0)
		// What the service sends after ~10 s without speech.
		say(conn, 1, "apd", nil, "rlt", 2, "")
	})
	err := recognize(context.Background(), Options{}, speaker(500, 5*time.Millisecond), func(string, int) {}, func() {}, 1<<30)
	if !errors.Is(err, ErrSilence) || connections.Load() != maxEmptyConnections {
		t.Fatalf("err = %v after %d connections", err, connections.Load())
	}
}

func TestServiceErrorIsNotRetried(t *testing.T) {
	connections := fakeService(t, func(conn *websocket.Conn) {
		hear(conn, 0)
		conn.WriteJSON(map[string]any{"code": 11200, "message": "licc failed"})
		hear(conn, 2)
	})
	err := recognize(context.Background(), Options{}, speaker(500, 5*time.Millisecond), func(string, int) {}, func() {}, 1<<30)
	if err == nil || !strings.Contains(err.Error(), "11200") || connections.Load() != 1 {
		t.Fatalf("err = %v after %d connections", err, connections.Load())
	}
}

func TestEndPauseStopsAfterFirstUtterance(t *testing.T) {
	connections := fakeService(t, func(conn *websocket.Conn) {
		first := hear(conn, 0)
		if first["business"].(map[string]any)["eos"] != 2000.0 {
			t.Errorf("eos not requested: %v", first["business"])
		}
		say(conn, 1, "apd", nil, "rlt", 1, "你好")
		say(conn, 2, "apd", nil, "rlt", 2, "。")
		hear(conn, 2)
	})
	var updates []update
	started := time.Now()
	err := recognize(context.Background(), Options{EndPause: 2 * time.Second}, speaker(500, 5*time.Millisecond), collect(&updates), func() {}, 1<<30)
	last := updates[len(updates)-1]
	if err != nil || last != (update{"你好。", 9}) || connections.Load() != 1 || time.Since(started) > 2*time.Second {
		t.Fatalf("err = %v, last = %v, %d connections, took %v", err, last, connections.Load(), time.Since(started))
	}
}

// wavPCMData walks RIFF chunks properly to extract the "data" payload instead
// of blindly searching for the ASCII substring "data".
func wavPCMData(data []byte) ([]byte, error) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, errors.New("not a RIFF/WAVE file")
	}
	for off := 12; off+8 <= len(data); {
		id := string(data[off : off+4])
		size := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		start := off + 8
		if size < 0 || start+size > len(data) {
			return nil, fmt.Errorf("truncated %q chunk", id)
		}
		if id == "data" {
			return data[start : start+size], nil
		}
		off = start + size
		if size%2 == 1 {
			off++ // RIFF chunks are word-aligned.
		}
	}
	return nil, errors.New("missing data chunk")
}

func TestWavPCMDataSkipsMetadataChunks(t *testing.T) {
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(0))
	wav.WriteString("WAVE")
	// Metadata chunk whose payload contains the literal bytes "data".
	wav.WriteString("LIST")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(8))
	wav.WriteString("metadata")
	// Actual PCM data chunk.
	want := []byte{1, 2, 3, 4, 5, 6}
	wav.WriteString("data")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(len(want)))
	wav.Write(want)

	got, err := wavPCMData(wav.Bytes())
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("wavPCMData = %v, %v; want %v", got, err, want)
	}
}

func TestResolveCredentialsOverride(t *testing.T) {
	t.Setenv("KOTOTYPE_XF_APP_ID", "")
	t.Setenv("KOTOTYPE_XF_APP_KEY", "")
	t.Setenv("KOTOTYPE_XF_APP_SECRET", "")
	t.Setenv("KOTOTYPE_XF_ENDPOINT", "")
	if _, err := resolveCredentials(Options{}); err == nil {
		t.Fatal("expected error when no credentials are configured")
	}

	t.Setenv("KOTOTYPE_XF_APP_ID", "ENV_APP")
	t.Setenv("KOTOTYPE_XF_APP_KEY", "ENV_KEY")
	t.Setenv("KOTOTYPE_XF_APP_SECRET", "ENV_SEC")
	t.Setenv("KOTOTYPE_XF_ENDPOINT", "wss://example.test/v2/iat")

	cred, err := resolveCredentials(Options{AppID: "OPT_APP"})
	if err != nil {
		t.Fatal(err)
	}
	if cred.appID != "OPT_APP" || cred.key != "ENV_KEY" || cred.secret != "ENV_SEC" || cred.endpoint.Host != "example.test" {
		t.Fatalf("unexpected credentials: %+v", cred)
	}
}

func TestServePCMBacklogDoesNotDeadlockStdin(t *testing.T) {
	unblock := make(chan struct{})
	defer close(unblock)
	fakeService(t, func(conn *websocket.Conn) {
		// Stall WebSocket reads after opening so pcmCh fills up.
		<-unblock
	})

	inR, inW := io.Pipe()
	events := make(chan Event, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(inR, func(ev Event) { events <- ev })
	}()

	_, _ = io.WriteString(inW, "start {}\n")
	// Flood more than the 128-frame channel buffer; stdin writes must not deadlock.
	chunk := make([]byte, 1280)
	floodDone := make(chan struct{})
	go func() {
		defer close(floodDone)
		for range 200 {
			_, _ = fmt.Fprintf(inW, "pcm %d\n", len(chunk))
			_, _ = inW.Write(chunk)
		}
	}()
	select {
	case <-floodDone:
	case <-time.After(2 * time.Second):
		t.Fatal("serve stdin deadlocked while pcmCh was full")
	}

	var got Event
	select {
	case got = <-events:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for backlog error event")
	}
	if got.Error == "" || !got.Done {
		t.Fatalf("expected error+done on backlog, got %+v", got)
	}
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not exit after EOF")
	}
}

func TestServeEndPauseCancelAndOversizedPCM(t *testing.T) {
	fakeService(t, func(conn *websocket.Conn) {
		hear(conn, 0)
		say(conn, 1, "apd", nil, "rlt", 2, "自动停顿。")
		hear(conn, 2)
	}, func(conn *websocket.Conn) {
		// Second session stalls after end so cancel must interrupt it promptly.
		hear(conn, 0)
		hear(conn, 2)
		time.Sleep(5 * time.Second)
	})

	inR, inW := io.Pipe()
	events := make(chan Event, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(inR, func(ev Event) { events <- ev })
	}()

	// Session 1: EndPause finishes on its own without requiring "end".
	_, _ = io.WriteString(inW, "start {\"end_pause_ms\":1500}\n")
	chunk := make([]byte, 1280)
	for range 5 {
		_, _ = fmt.Fprintf(inW, "pcm %d\n", len(chunk))
		_, _ = inW.Write(chunk)
		time.Sleep(10 * time.Millisecond)
	}
	var gotText string
	var sawDone bool
	deadline := time.After(2 * time.Second)
	for !sawDone {
		select {
		case ev := <-events:
			if ev.Text != "" {
				gotText = ev.Text
			}
			if ev.Done {
				sawDone = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for EndPause done event")
		}
	}
	if gotText != "自动停顿。" {
		t.Fatalf("gotText = %q, want 自动停顿。", gotText)
	}

	// Session 2: "end" must not block stdin from processing "cancel".
	_, _ = io.WriteString(inW, "start {}\n")
	_, _ = fmt.Fprintf(inW, "pcm %d\n", len(chunk))
	_, _ = inW.Write(chunk)
	_, _ = io.WriteString(inW, "end\n")
	time.Sleep(30 * time.Millisecond)
	cancelStart := time.Now()
	_, _ = io.WriteString(inW, "cancel\n")

	sawDone = false
	deadline = time.After(2 * time.Second)
	for !sawDone {
		select {
		case ev := <-events:
			if ev.Done {
				sawDone = true
			}
		case <-deadline:
			t.Fatal("cancel while ending timed out (blocked by end)")
		}
	}
	if time.Since(cancelStart) > time.Second {
		t.Fatalf("cancel took too long: %v", time.Since(cancelStart))
	}

	// Oversized PCM frame must report an error and exit cleanly.
	_, _ = fmt.Fprintf(inW, "pcm %d\n", maxPCMChunk+1)
	select {
	case ev := <-events:
		if ev.Error == "" || !ev.Done {
			t.Fatalf("expected error+done for oversized pcm, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for oversized pcm rejection")
	}
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not exit after oversized pcm")
	}
}

func TestHandshakeAuthRejection(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		wantSubstr []string
		denySubstr string
	}{
		{
			name:       "401 unauthorized",
			status:     http.StatusUnauthorized,
			wantSubstr: []string{"鉴权被拒绝", "401", "请检查接口凭证或系统时间"},
		},
		{
			name:       "403 forbidden",
			status:     http.StatusForbidden,
			wantSubstr: []string{"鉴权被拒绝", "403", "请检查接口凭证或系统时间"},
		},
		{
			name:       "502 bad gateway",
			status:     http.StatusBadGateway,
			wantSubstr: []string{"握手被拒绝", "502"},
			denySubstr: "鉴权被拒绝",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KOTOTYPE_XF_APP_ID", "TEST_APP")
			t.Setenv("KOTOTYPE_XF_APP_KEY", "TEST_KEY")
			t.Setenv("KOTOTYPE_XF_APP_SECRET", "TEST_SEC")

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "rejected", tc.status)
			}))
			real := endpoint
			endpoint = url.URL{Scheme: "ws", Host: server.Listener.Addr().String(), Path: "/v2/iat"}
			t.Cleanup(func() {
				endpoint = real
				server.Close()
			})

			err := recognize(context.Background(), Options{}, speaker(1, time.Millisecond), func(string, int) {}, func() {}, 1<<30)
			if err == nil {
				t.Fatalf("expected error for HTTP %d", tc.status)
			}
			for _, sub := range tc.wantSubstr {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("err = %q, want substring %q", err.Error(), sub)
				}
			}
			if tc.denySubstr != "" && strings.Contains(err.Error(), tc.denySubstr) {
				t.Errorf("err = %q, must not contain %q", err.Error(), tc.denySubstr)
			}
		})
	}
}

func TestTrimIdleMemory(t *testing.T) {
	trimIdleMemory()
}

func TestServeConsecutiveSessionsAndIdleTrim(t *testing.T) {
	origDelay, origFn := idleTrimDelay, idleTrimFunc
	t.Cleanup(func() {
		idleTrimDelay = origDelay
		idleTrimFunc = origFn
	})

	var trimCount atomic.Int32
	trimmed := make(chan struct{}, 8)
	idleTrimDelay = 40 * time.Millisecond
	idleTrimFunc = func() {
		trimCount.Add(1)
		select {
		case trimmed <- struct{}{}:
		default:
		}
	}

	replies := []string{"第一轮。", "第二轮。", "第三轮。", "第四轮。"}
	scripts := make([]func(*websocket.Conn), len(replies))
	for i, text := range replies {
		text := text
		scripts[i] = func(conn *websocket.Conn) {
			hear(conn, 0)
			hear(conn, 2)
			say(conn, 1, "apd", nil, "rlt", 2, text)
		}
	}
	connections := fakeService(t, scripts...)

	inR, inW := io.Pipe()
	events := make(chan Event, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(inR, func(ev Event) { events <- ev })
	}()

	chunk := make([]byte, 1280)
	runOne := func(wantText string) {
		t.Helper()
		_, _ = io.WriteString(inW, "start {}\n")
		_, _ = fmt.Fprintf(inW, "pcm %d\n", len(chunk))
		_, _ = inW.Write(chunk)
		_, _ = io.WriteString(inW, "end\n")

		var gotText string
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Error != "" {
					t.Fatalf("unexpected error event: %+v", ev)
				}
				if ev.Text != "" {
					gotText = ev.Text
				}
				if ev.Done {
					if gotText != wantText {
						t.Fatalf("gotText = %q, want %q", gotText, wantText)
					}
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for session %q", wantText)
			}
		}
	}

	// Session 1 completes and goes idle -> idle trim must fire once.
	runOne("第一轮。")
	select {
	case <-trimmed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for idle memory trim after session 1")
	}
	if got := trimCount.Load(); got != 1 {
		t.Fatalf("trimCount after session 1 = %d, want 1", got)
	}

	// Consecutive sessions 2 and 3 must stay isolated and trim once idle again.
	runOne("第二轮。")
	runOne("第三轮。")
	select {
	case <-trimmed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for idle memory trim after session 3")
	}
	if got := trimCount.Load(); got < 2 {
		t.Fatalf("trimCount after session 3 = %d, want >= 2", got)
	}

	// Session 4 followed immediately by EOF must exit cleanly with no post-exit trim.
	runOne("第四轮。")
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not exit cleanly on EOF")
	}
	afterExit := trimCount.Load()
	time.Sleep(80 * time.Millisecond)
	if got := trimCount.Load(); got != afterExit {
		t.Fatalf("idle trim fired after serve exit: before=%d after=%d", afterExit, got)
	}
	if got := connections.Load(); got != int32(len(replies)) {
		t.Fatalf("connections = %d, want %d", got, len(replies))
	}
}

// TestLive dictates TEST_WAV (16 kHz mono 16-bit) to the real service at
// microphone speed. TEST_LANGUAGE and TEST_END_PAUSE select Options.
func TestLive(t *testing.T) {
	path := os.Getenv("TEST_WAV")
	if path == "" {
		t.Skip("set TEST_WAV to a 16 kHz mono 16-bit WAV file to dictate it to the real service")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := wavPCMData(data)
	if err != nil {
		t.Fatal(err)
	}
	options := Options{Language: os.Getenv("TEST_LANGUAGE")}
	options.EndPause, _ = time.ParseDuration(os.Getenv("TEST_END_PAUSE"))
	started := time.Now()
	var last update
	err = Recognize(context.Background(), options, func(ctx context.Context, send func([]byte) error, ready func()) error {
		ready()
		// Trailing silence lets the service close the utterance by itself.
		for _, chunk := range [][]byte{pcm, make([]byte, 32000*4)} {
			for len(chunk) > 0 {
				n := min(1280, len(chunk))
				if err := send(chunk[:n]); err != nil {
					return err
				}
				chunk = chunk[n:]
				time.Sleep(40 * time.Millisecond)
			}
		}
		return nil
	}, func(text string, stable int) {
		last = update{text, stable}
		t.Logf("%6dms stable=%-3d %s", time.Since(started).Milliseconds(), stable, text)
	}, func() {})
	if err != nil || last.text == "" || last.stable != len(last.text) {
		t.Fatalf("err = %v, last = %v", err, last)
	}
}
