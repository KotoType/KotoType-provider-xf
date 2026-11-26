// Command kototype-provider-xf is an external iFlytek speech recognition
// provider for KotoType. Place the built executable in KotoType's `providers/`
// directory.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var version = "dev"

type Choice struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type Condition struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type Field struct {
	Key         string     `json:"key"`
	Label       string     `json:"label"`
	Type        string     `json:"type,omitempty"`
	Placeholder string     `json:"placeholder,omitempty"`
	Choices     []Choice   `json:"choices,omitempty"`
	When        *Condition `json:"when,omitempty"`
}

type Manifest struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Version string  `json:"version,omitempty"`
	Serve   bool    `json:"serve,omitempty"`
	Fields  []Field `json:"fields,omitempty"`
}

type Request struct {
	Options    map[string]string `json:"options,omitempty"`
	EndPauseMs int64             `json:"end_pause_ms,omitempty"`
}

type Event struct {
	Text    string `json:"text,omitempty"`
	Stable  int    `json:"stable,omitempty"`
	Error   string `json:"error,omitempty"`
	Silence bool   `json:"silence,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

func main() {
	switch {
	case slices.Contains(os.Args[1:], "--manifest"):
		authChoices := []Choice{
			{Value: "", Name: "环境变量 / 默认"},
			{Value: "custom", Name: "自定义服务凭证"},
		}
		m := Manifest{
			ID:      "xf",
			Name:    "讯飞语音识别",
			Version: version,
			Serve:   true,
			Fields: []Field{
				{Key: "language", Label: "语言", Type: "select", Choices: Languages},
				{
					Key:     "domain",
					Label:   "领域优化",
					Type:    "select",
					Choices: Domains,
					When:    &Condition{Key: "language", Value: ""},
				},
				{Key: "auth", Label: "接口凭证", Type: "select", Choices: authChoices},
				{
					Key:         "app_id",
					Label:       "AppID",
					Type:        "text",
					Placeholder: "自定义服务 / 兼容接口 AppID",
					When:        &Condition{Key: "auth", Value: "custom"},
				},
				{
					Key:         "app_key",
					Label:       "AppKey",
					Type:        "text",
					Placeholder: "自定义服务 / 兼容接口 AppKey",
					When:        &Condition{Key: "auth", Value: "custom"},
				},
				{
					Key:         "app_secret",
					Label:       "AppSecret",
					Type:        "password",
					Placeholder: "自定义服务 / 兼容接口 AppSecret",
					When:        &Condition{Key: "auth", Value: "custom"},
				},
				{
					Key:         "endpoint",
					Label:       "服务地址",
					Type:        "text",
					Placeholder: "兼容接口 WebSocket 地址（wss://...，留空用默认）",
					When:        &Condition{Key: "auth", Value: "custom"},
				},
			},
		}
		_ = json.NewEncoder(os.Stdout).Encode(m)
	case slices.Contains(os.Args[1:], "--recognize"):
		runRecognize()
	case slices.Contains(os.Args[1:], "--serve"):
		runServe()
	default:
		fmt.Fprintln(os.Stderr, "kototype-provider-xf: KotoType 语音识别模块（请放置于 KotoType 的 providers 目录中由主程序加载）")
		os.Exit(2)
	}
}

func runRecognize() {
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		emit(Event{Error: "读取识别参数失败：" + err.Error()})
		return
	}
	var req Request
	if len(line) > 0 {
		if err := json.Unmarshal(line, &req); err != nil {
			emit(Event{Error: "解析识别参数失败：" + err.Error()})
			return
		}
	}
	opts := optionsFromRequest(req)
	record := func(ctx context.Context, send func([]byte) error, ready func()) error {
		ready()
		buf := make([]byte, 1280)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				if sendErr := send(buf[:n]); sendErr != nil {
					return sendErr
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	err = Recognize(context.Background(), opts, record, func(text string, stable int) {
		emit(Event{Text: text, Stable: stable})
	}, func() {})
	switch {
	case errors.Is(err, ErrSilence):
		emit(Event{Silence: true})
	case err != nil:
		emit(Event{Error: err.Error()})
	}
}

const maxPCMChunk = 1 << 20 // 1 MiB safety cap per framed PCM chunk.

var errPCMBacklog = errors.New("音频发送积压，已中止当前识别")

func optionsFromRequest(req Request) Options {
	opts := Options{
		Language: req.Options["language"],
		Domain:   req.Options["domain"],
		EndPause: time.Duration(req.EndPauseMs) * time.Millisecond,
	}
	if req.Options["auth"] == "custom" {
		opts.AppID = req.Options["app_id"]
		opts.AppKey = req.Options["app_key"]
		opts.AppSecret = req.Options["app_secret"]
		opts.Endpoint = req.Options["endpoint"]
	}
	return opts
}

// runServe keeps the provider process alive across dictation sessions.
// Stdin commands:
//   - "start <json>\n"
//   - "pcm <len>\n" followed by <len> raw PCM bytes
//   - "end\n" (graceful finish; closes audio input without blocking cancel)
//   - "cancel\n" (abort active session immediately)
//
// EOF on stdin exits cleanly.
func runServe() {
	serve(os.Stdin, emit)
}

// Overridden by tests to verify idle memory trimming without waiting.
var (
	idleTrimDelay = 5 * time.Second
	idleTrimFunc  = trimIdleMemory
)

func serve(in io.Reader, sendEvent func(Event)) {
	reader := bufio.NewReader(in)
	var (
		pcmCh      chan []byte
		pcmClosed  bool
		sessCancel context.CancelCauseFunc
		sessDone   chan struct{}

		trimMu     sync.Mutex
		trimGen    uint64
		trimTimer  *time.Timer
		trimClosed bool
		trimWG     sync.WaitGroup
	)
	cancelTrim := func() uint64 {
		trimMu.Lock()
		trimGen++
		gen := trimGen
		if trimTimer != nil {
			trimTimer.Stop()
			trimTimer = nil
		}
		trimMu.Unlock()
		return gen
	}
	scheduleTrim := func(gen uint64) {
		trimMu.Lock()
		if trimClosed || trimGen != gen {
			trimMu.Unlock()
			return
		}
		if trimTimer != nil {
			trimTimer.Stop()
		}
		fn := idleTrimFunc
		trimTimer = time.AfterFunc(idleTrimDelay, func() {
			trimMu.Lock()
			if trimClosed || trimGen != gen {
				trimMu.Unlock()
				return
			}
			trimTimer = nil
			trimWG.Add(1)
			trimMu.Unlock()
			defer trimWG.Done()
			fn()
		})
		trimMu.Unlock()
	}
	defer func() {
		trimMu.Lock()
		trimClosed = true
		if trimTimer != nil {
			trimTimer.Stop()
			trimTimer = nil
		}
		trimMu.Unlock()
		trimWG.Wait()
	}()

	closePCM := func() {
		if pcmCh != nil && !pcmClosed {
			close(pcmCh)
			pcmClosed = true
		}
	}
	waitSession := func(abort bool) {
		if sessDone == nil {
			return
		}
		if abort && sessCancel != nil {
			sessCancel(context.Canceled)
		}
		closePCM()
		<-sessDone
		pcmCh, pcmClosed, sessCancel, sessDone = nil, false, nil, nil
	}

	for {
		line, err := reader.ReadString('\n')
		if err != nil && len(line) == 0 {
			waitSession(true)
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(cmd, "start "):
			waitSession(true)
			var req Request
			if uErr := json.Unmarshal([]byte(strings.TrimPrefix(cmd, "start ")), &req); uErr != nil {
				sendEvent(Event{Error: "解析识别参数失败：" + uErr.Error(), Done: true})
				continue
			}
			gen := cancelTrim()
			ctx, cancel := context.WithCancelCause(context.Background())
			ch := make(chan []byte, 128)
			done := make(chan struct{})
			pcmCh, pcmClosed, sessCancel, sessDone = ch, false, cancel, done

			opts := optionsFromRequest(req)
			go func() {
				defer close(done)
				defer cancel(nil)
				record := func(rctx context.Context, send func([]byte) error, ready func()) error {
					ready()
					for {
						select {
						case <-rctx.Done():
							return rctx.Err()
						case chunk, ok := <-ch:
							if !ok {
								return nil
							}
							if sendErr := send(chunk); sendErr != nil {
								return sendErr
							}
						}
					}
				}
				rErr := Recognize(ctx, opts, record, func(text string, stable int) {
					sendEvent(Event{Text: text, Stable: stable})
				}, func() {})
				cause := context.Cause(ctx)
				switch {
				case errors.Is(cause, errPCMBacklog):
					sendEvent(Event{Error: errPCMBacklog.Error(), Done: true})
				case ctx.Err() != nil:
					sendEvent(Event{Done: true})
				case errors.Is(rErr, ErrSilence):
					sendEvent(Event{Silence: true, Done: true})
				case rErr != nil:
					sendEvent(Event{Error: rErr.Error(), Done: true})
				default:
					sendEvent(Event{Done: true})
				}
			drain:
				for range cap(ch) {
					select {
					case _, ok := <-ch:
						if !ok {
							break drain
						}
					default:
						break drain
					}
				}
				scheduleTrim(gen)
			}()

		case strings.HasPrefix(cmd, "pcm "):
			n, pErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(cmd, "pcm ")))
			if pErr != nil || n < 0 || n > maxPCMChunk {
				sendEvent(Event{Error: "无效的音频帧长度", Done: true})
				waitSession(true)
				return
			}
			buf := make([]byte, n)
			if _, rErr := io.ReadFull(reader, buf); rErr != nil {
				waitSession(true)
				return
			}
			if pcmCh != nil && !pcmClosed && sessDone != nil {
				select {
				case pcmCh <- buf:
				case <-sessDone:
				default:
					// Never block stdin on a stalled recognizer; abort the session
					// asynchronously so subsequent cancel/start commands stay responsive.
					sessCancel(errPCMBacklog)
					closePCM()
				}
			}

		case cmd == "end":
			// Non-blocking: let the active session finish trailing results while
			// keeping stdin responsive to an immediate "cancel" or next "start".
			closePCM()

		case cmd == "cancel":
			waitSession(true)
		}
		if err != nil {
			waitSession(true)
			return
		}
	}
}

var outMu sync.Mutex

func emit(ev Event) {
	outMu.Lock()
	defer outMu.Unlock()
	_ = json.NewEncoder(os.Stdout).Encode(ev)
}
