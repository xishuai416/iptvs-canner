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

func TestIsMediaBytesShortTS(t *testing.T) {
	body := make([]byte, 188)
	body[0] = 0x47
	// 188-byte buffer: only byte 0 is 0x47, must not panic
	if isMediaBytes(body, "application/octet-stream") {
		t.Fatalf("188-byte body without second sync should not be accepted")
	}
	// 200-byte buffer with sync at 0 and 188
	b2 := make([]byte, 200)
	b2[0] = 0x47
	b2[188] = 0x47
	if !isMediaBytes(b2, "application/octet-stream") {
		t.Fatalf("200-byte TS with two sync bytes should be accepted")
	}
}

func TestIsAudioOnlyVariant(t *testing.T) {
	if !isAudioOnlyVariant(`#EXT-X-STREAM-INF:BANDWIDTH=128000,CODECS="mp4a.40.2"`) {
		t.Fatal("audio-only variant should be detected")
	}
	if isAudioOnlyVariant(`#EXT-X-STREAM-INF:BANDWIDTH=1200000,CODECS="avc1.64001f,mp4a.40.2"`) {
		t.Fatal("video+audio variant should not be audio-only")
	}
	if isAudioOnlyVariant(`#EXT-X-STREAM-INF:BANDWIDTH=1200000`) {
		t.Fatal("variant without CODECS should not be assumed audio-only")
	}
}

func TestNormName(t *testing.T) {
	if normName("CCTV-1 高清") != "CCTV1" || normName("ＣＣＴＶ５＋") != "CCTV5+" {
		t.Fatalf("unexpected norm: %s / %s", normName("CCTV-1 高清"), normName("ＣＣＴＶ５＋"))
	}
}
