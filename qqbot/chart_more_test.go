package qqbot

import (
	"bytes"
	"image"
	"image/color"
	"testing"
)

func TestEllipsize(t *testing.T) {
	if got := ellipsize("hello", 10); got != "hello" {
		t.Errorf("不超长应原样: %q", got)
	}
	if got := ellipsize("hello", 4); got != "hel…" {
		t.Errorf("截断应 hel…: %q", got)
	}
	if got := ellipsize("中文测试", 3); got != "中文…" {
		t.Errorf("中文按 rune 截断: %q", got)
	}
}

func TestRenderTilesAndEventList(t *testing.T) {
	if _, err := RenderTiles("空", nil, 3, ""); err == nil {
		t.Error("空 tiles 应报错")
	}
	if _, err := RenderEventList("空", nil, ""); err == nil {
		t.Error("空 events 应报错")
	}

	tiles := []Tile{{Label: "零号大坝", Value: "1234"}, {Label: "长弓溪谷", Value: "5678"}}
	b, err := RenderTiles("密码", tiles, 3, "")
	if err != nil || len(b) < 8 || !bytes.HasPrefix(b, []byte("\x89PNG")) {
		t.Errorf("RenderTiles: err=%v len=%d", err, len(b))
	}
	// perRow 越界 → 回落默认 3
	if _, err := RenderTiles("密码", tiles, 9, ""); err != nil {
		t.Errorf("perRow 越界应回落默认: %v", err)
	}
	if _, err := RenderTiles("密码", tiles, 0, ""); err != nil {
		t.Errorf("perRow=0 应回落默认: %v", err)
	}

	events := make([]EventRow, 10)
	for i := range events {
		events[i] = EventRow{Name: "活动", Time: "10-01", Item: "奖励"}
	}
	b, err = RenderEventList("活动日历", events, "")
	if err != nil || len(b) == 0 || !bytes.HasPrefix(b, []byte("\x89PNG")) {
		t.Errorf("RenderEventList: err=%v len=%d", err, len(b))
	}
}

func TestDrawIcon(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 10, 10))
	drawIcon(dst, nil, 0, 0, 5) // nil → 直接返回，不 panic

	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			src.Set(x, y, color.RGBA{R: 255, G: 0, B: 0, A: 255})
		}
	}
	drawIcon(dst, src, 1, 1, 5)
	r, _, _, a := dst.At(2, 2).RGBA()
	if r != 0xffff || a != 0xffff {
		t.Errorf("drawIcon 未绘制: r=%v a=%v", r, a)
	}
}
