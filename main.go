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
	Key     string     `json:"key"`
	Label   string     `json:"label"`
	Type    string     `json:"type,omitempty"`
	Choices []Choice   `json:"choices,omitempty"`
	When    *Condition `json:"when,omitempty"`
}

type Manifest struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Version string  `json:"version,omitempty"`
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
}

func main() {
	switch {
	case slices.Contains(os.Args[1:], "--manifest"):
		m := Manifest{
			ID:      "xf",
			Name:    "讯飞输入法语音",
			Version: version,
			Fields: []Field{
				{Key: "language", Label: "语言", Type: "select", Choices: Languages},
				{
					Key:     "domain",
					Label:   "领域优化",
					Type:    "select",
					Choices: Domains,
					When:    &Condition{Key: "language", Value: ""},
				},
			},
		}
		_ = json.NewEncoder(os.Stdout).Encode(m)
	case slices.Contains(os.Args[1:], "--recognize"):
		runRecognize()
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
	opts := Options{
		Language: req.Options["language"],
		Domain:   req.Options["domain"],
		EndPause: time.Duration(req.EndPauseMs) * time.Millisecond,
	}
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

var outMu sync.Mutex

func emit(ev Event) {
	outMu.Lock()
	defer outMu.Unlock()
	_ = json.NewEncoder(os.Stdout).Encode(ev)
}
