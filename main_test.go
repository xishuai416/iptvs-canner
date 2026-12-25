package main

import "testing"

func TestParseTextM3U(t *testing.T) {
	text := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-name=\"CCTV1\" group-title=\"央视频道\",CCTV1\n" +
		"http://example.com/cctv1.m3u8\n" +
		"#EXTINF:-1 tvg-name=\"浙江卫视\" group-title=\"卫视频道\",浙江卫视\n" +
		"https://example.com/zj.m3u8\n"
	entries := parseText(text, "test", "a.m3u", 100)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].Display != "CCTV1" || entries[0].URL != "http://example.com/cctv1.m3u8" {
		t.Fatalf("unexpected first entry: %+v", entries[0])
	}
}

func TestParseTextTXT(t *testing.T) {
	text := "央视频道,#genre#\nCCTV1,http://example.com/cctv1.m3u8\n"
	entries := parseText(text, "test", "a.txt", 90)
	if len(entries) != 1 || entries[0].Group != "央视频道" {
		t.Fatalf("unexpected TXT parse: %+v", entries)
	}
}

func TestNormName(t *testing.T) {
	if normName("CCTV-1 高清") != "CCTV1" || normName("ＣＣＴＶ５＋") != "CCTV5+" {
		t.Fatalf("unexpected norm: %s / %s", normName("CCTV-1 高清"), normName("ＣＣＴＶ５＋"))
	}
}
