package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

type RepoConfig struct {
	Name           string   `json:"name"`
	URL            string   `json:"url"`
	Branch         string   `json:"branch"`
	Enabled        bool     `json:"enabled"`
	Priority       int      `json:"priority"`
	MaxFileAgeDays int      `json:"max_file_age_days"`
	Include        []string `json:"include"`
	Exclude        []string `json:"exclude"`
}

type ReposFile struct {
	Repos []RepoConfig `json:"repos"`
}

type Settings struct {
	Depth                int      `json:"depth"`
	Workers              int      `json:"workers"`
	Probe                bool     `json:"probe"`
	ProbeTimeout         int      `json:"probe_timeout"`
	ProbeBytes           int      `json:"probe_bytes"`
	MaxURLs              int      `json:"max_urls"`
	EPGURL               string   `json:"epg_url"`
	ExcludeURLPatterns   []string `json:"exclude_url_patterns"`
	ExcludeGroupPatterns []string `json:"exclude_group_patterns"`
	ExcludeNamePatterns  []string `json:"exclude_name_patterns"`
	FFProbe              bool     `json:"ffprobe"`
	FFProbeWorkers       int      `json:"ffprobe_workers"`
	StrictCodecs         bool     `json:"strict_codecs"`
}

type Entry struct {
	Display  string  `json:"display"`
	Name     string  `json:"name"`
	Group    string  `json:"group"`
	Logo     string  `json:"logo"`
	TvgID    string  `json:"tvg_id"`
	Chno     string  `json:"chno"`
	URL      string  `json:"url"`
	Source   string  `json:"source"`
	Path     string  `json:"path"`
	Priority int     `json:"priority"`
	Latency  int     `json:"latency_ms,omitempty"`
	Speed    float64 `json:"speed_kbps,omitempty"`
}

type RepoResult struct {
	Name           string   `json:"name"`
	SHA            string   `json:"sha"`
	CandidateFiles int      `json:"candidate_files"`
	SelectedFiles  int      `json:"selected_files"`
	Files          []string `json:"files"`
	RawEntries     int      `json:"entries"`
	Error          string   `json:"error,omitempty"`
	entries        []Entry
}

type State struct {
	GeneratedAt string            `json:"generated_at"`
	Repos       map[string]RepoSt `json:"repos"`
	Channels    map[string]string `json:"channels"`
}

type RepoSt struct {
	SHA   string   `json:"sha"`
	Files []string `json:"files"`
}

type FailRec struct {
	Fails    int    `json:"fails"`
	LastFail string `json:"last_fail"`
	NextTry  string `json:"next_try"`
	Reason   string `json:"reason,omitempty"`
}

type Report struct {
	GeneratedAt     string         `json:"generated_at"`
	Probe           bool           `json:"probe"`
	Repos           []RepoResult   `json:"repos"`
	RawEntries      int            `json:"raw_entries"`
	UniqueURLs      int            `json:"unique_urls"`
	Probed          int            `json:"probed"`
	SkippedCached   int            `json:"skipped_cached"`
	AllChannels     int            `json:"all_channels"`
	Channels        int            `json:"channels"`
	ChangedRepos    []string       `json:"changed_repos"`
	AddedChannels   int            `json:"added_channels"`
	RemovedChannels int            `json:"removed_channels"`
	FailureReasons  map[string]int `json:"failure_reasons,omitempty"`
}

var strictCodecs = true

var (
	attrRe      = regexp.MustCompile(`([\w-]+)="([^"]*)"`)
	dateNameRe  = regexp.MustCompile(`^\d{4}[-/年]\d{1,2}[-/月]\d{1,2}`)
	noiseSuffix = regexp.MustCompile(`(?i)(高清|标清|超清|蓝光|HD|SD|UHD|4K|8K)$`)
)

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return out.String(), fmt.Errorf("git %s: %v: %s", strings.Join(args[:min(3, len(args))], " "), err, msg)
	}
	return out.String(), nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func cleanURL(raw string) string {
	u := strings.TrimSpace(raw)
	if i := strings.IndexByte(u, '#'); i >= 0 {
		u = strings.TrimSpace(u[:i])
	}
	lu := strings.ToLower(u)
	if !strings.HasPrefix(lu, "http://") && !strings.HasPrefix(lu, "https://") {
		return ""
	}
	return u
}

func urlKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	host := strings.ToLower(u.Hostname())
	port := ""
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		port = ":" + p
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	key := strings.ToLower(u.Scheme) + "://" + host + port + path
	if u.RawQuery != "" {
		key += "?" + u.RawQuery
	}
	return key
}

func normName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(unicode.ToUpper(r - 0xFEE0))
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '+':
			b.WriteRune(unicode.ToUpper(r))
		}
	}
	return noiseSuffix.ReplaceAllString(b.String(), "")
}

func parseText(text string, source, path string, priority int) []Entry {
	text = strings.TrimPrefix(text, "\uFEFF")
	lines := strings.Split(text, "\n")
	var entries []Entry
	if len(lines) == 0 {
		return entries
	}
	if strings.HasPrefix(strings.TrimSpace(lines[0]), "#EXTM3U") {
		var pending *Entry
		for _, raw := range lines[1:] {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "#EXTINF") {
				attrs := map[string]string{}
				for _, m := range attrRe.FindAllStringSubmatch(line, -1) {
					attrs[m[1]] = m[2]
				}
				display := ""
				if i := strings.LastIndexByte(line, ','); i >= 0 {
					display = strings.TrimSpace(line[i+1:])
				}
				name := attrs["tvg-name"]
				if name == "" {
					name = display
				}
				if name == "" {
					continue
				}
				if display == "" {
					display = name
				}
				pending = &Entry{
					Display: display, Name: name, Group: attrs["group-title"],
					Logo: attrs["tvg-logo"], TvgID: attrs["tvg-id"], Chno: attrs["tvg-chno"],
					Source: source, Path: path, Priority: priority,
				}
			} else if pending != nil && (strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://")) {
				if u := cleanURL(line); u != "" {
					e := *pending
					e.URL = u
					entries = append(entries, e)
				}
				pending = nil
			}
		}
		return entries
	}

	group := ""
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		idx := strings.IndexByte(line, ',')
		if idx <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		rest := strings.TrimSpace(line[idx+1:])
		if strings.HasSuffix(rest, "#genre#") {
			group = name
			continue
		}
		u := cleanURL(rest)
		if u == "" {
			continue
		}
		if dateNameRe.MatchString(name) || strings.Contains(u, "bdstatic.com/mda-") {
			continue
		}
		entries = append(entries, Entry{
			Display: name, Name: name, Group: group, URL: u,
			Source: source, Path: path, Priority: priority,
		})
	}
	return entries
}

func compilePatterns(patterns []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range patterns {
		if re, err := regexp.Compile("(?i)" + p); err == nil {
			out = append(out, re)
		}
	}
	return out
}

func matchAny(reList []*regexp.Regexp, s string) bool {
	for _, re := range reList {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func loadRepo(item RepoConfig, cacheDir string, depth int) RepoResult {
	res := RepoResult{Name: item.Name}
	branch := item.Branch
	if branch == "" {
		branch = "main"
	}
	dir := filepath.Join(cacheDir, strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(item.Name))

	_, err := os.Stat(filepath.Join(dir, ".git"))
	if os.IsNotExist(err) {
		_ = os.MkdirAll(filepath.Dir(dir), 0755)
		_, err = runGit("", "clone", "--depth", strconv.Itoa(depth), "--filter=blob:none",
			"--no-checkout", "--single-branch", "--branch", branch, item.URL, dir)
		if err != nil {
			res.Error = err.Error()
			return res
		}
	} else {
		if _, err = runGit(dir, "fetch", "--depth", strconv.Itoa(depth), "origin", branch); err == nil {
			_, _ = runGit(dir, "update-ref", "refs/heads/"+branch, "FETCH_HEAD")
			_, _ = runGit(dir, "symbolic-ref", "HEAD", "refs/heads/"+branch)
		}
		// keep last good cache on fetch failure
	}

	shaOut, err := runGit(dir, "rev-parse", "HEAD")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.SHA = strings.TrimSpace(shaOut)

	treeOut, err := runGit(dir, "ls-tree", "-r", "--name-only", "HEAD")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	inc := compilePatterns(item.Include)
	exc := compilePatterns(item.Exclude)
	var candidates []string
	for _, p := range strings.Split(treeOut, "\n") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if len(inc) > 0 && !matchAny(inc, p) {
			continue
		}
		if matchAny(exc, p) {
			continue
		}
		candidates = append(candidates, p)
	}
	res.CandidateFiles = len(candidates)

	recent := candidates
	if item.MaxFileAgeDays > 0 && len(candidates) > 0 {
		since := time.Now().UTC().AddDate(0, 0, -item.MaxFileAgeDays).Format("2006-01-02")
		touched := map[string]bool{}
		for i := 0; i < len(candidates); i += 200 {
			end := min(i+200, len(candidates))
			args := append([]string{"log", "--since=" + since, "--name-only", "--pretty=format:", "HEAD", "--"}, candidates[i:end]...)
			out, _ := runGit(dir, args...)
			for _, l := range strings.Split(out, "\n") {
				if l = strings.TrimSpace(l); l != "" {
					touched[l] = true
				}
			}
		}
		recent = recent[:0]
		for _, p := range candidates {
			if touched[p] {
				recent = append(recent, p)
			}
		}
	}

	restore := func() error {
		for i := 0; i < len(recent); i += 200 {
			end := min(i+200, len(recent))
			args := append([]string{"restore", "--source=HEAD", "--worktree", "--"}, recent[i:end]...)
			if _, err := runGit(dir, args...); err != nil {
				return err
			}
		}
		return nil
	}
	if err := restore(); err != nil {
		// fallback: plain shallow clone without partial-clone blob filter
		_ = os.RemoveAll(dir)
		if _, err := runGit("", "clone", "--depth", strconv.Itoa(depth), "--no-checkout",
			"--single-branch", "--branch", branch, item.URL, dir); err != nil {
			res.Error = err.Error()
			return res
		}
		if out, err := runGit(dir, "rev-parse", "HEAD"); err == nil {
			res.SHA = strings.TrimSpace(out)
		}
		if err := restore(); err != nil {
			res.Error = err.Error()
			return res
		}
	}

	res.SelectedFiles = len(recent)
	res.Files = recent
	for _, p := range recent {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			continue
		}
		res.entries = append(res.entries, parseText(string(data), item.Name, p, item.Priority)...)
	}
	res.RawEntries = len(res.entries)
	return res
}

var (
	bandwidthRe = regexp.MustCompile(`BANDWIDTH=(\d+)`)
	mapURIRe    = regexp.MustCompile(`#EXT-X-MAP:URI="([^"]+)"`)
	keyMethodRe = regexp.MustCompile(`#EXT-X-KEY:.*METHOD=([^,\s]+)`)
	keyURIRe    = regexp.MustCompile(`#EXT-X-KEY:.*URI="([^"]+)"`)
	codecsRe    = regexp.MustCompile(`CODECS="([^"]+)"`)
)

func isAudioOnlyVariant(line string) bool {
	m := codecsRe.FindStringSubmatch(line)
	if len(m) < 2 {
		return false
	}
	c := strings.ToLower(m[1])
	for _, v := range []string{"avc", "hvc", "hev", "vp9", "av1", "mp4v", "mpeg2", "h264", "h265"} {
		if strings.Contains(c, v) {
			return false
		}
	}
	return true
}

func fetchSmall(raw string, client *http.Client, limit int, withRange bool) ([]byte, int, string, time.Duration, error) {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return nil, 0, "", 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) IPTV-Canner/1.0")
	req.Header.Set("Accept", "*/*")
	if withRange {
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, "", time.Since(start), err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, int64(limit)))
	return body, resp.StatusCode, strings.ToLower(resp.Header.Get("Content-Type")), time.Since(start), nil
}

func isMediaBytes(body []byte, ctype string) bool {
	if len(body) == 0 {
		return false
	}
	if len(body) >= 3 && string(body[:3]) == "FLV" {
		return true
	}
	if len(body) >= 189 && body[0] == 0x47 && body[188] == 0x47 {
		if len(body) < 377 || body[376] == 0x47 {
			return true
		}
	}
	if len(body) >= 12 && string(body[4:8]) == "ftyp" {
		return true
	}
	if len(body) >= 2 && body[0] == 0xFF && (body[1]&0xF0) == 0xF0 {
		return true // ADTS AAC / MP3
	}
	if strings.HasPrefix(ctype, "video/") || strings.HasPrefix(ctype, "audio/") {
		head := strings.ToLower(strings.TrimSpace(string(body[:min(len(body), 128)])))
		if !strings.HasPrefix(head, "<html") && !strings.HasPrefix(head, "<!doctype") &&
			!strings.HasPrefix(head, "{") && !strings.HasPrefix(head, "<?xml") {
			return true
		}
	}
	return false
}

// probeURL validates not just a 200 response, but that a real playable media
// segment can be fetched. Returns (ok, latency_ms, speed_kbps, reason).
func isDRM(playlist string) bool {
	m := keyMethodRe.FindStringSubmatch(playlist)
	return len(m) > 1 && strings.Contains(strings.ToUpper(m[1]), "SAMPLE-AES")
}

type ffprobeStream struct {
	CodecType string `json:"codec_type"`
	CodecName string `json:"codec_name"`
	Profile   string `json:"profile"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
}

type ffprobeOut struct {
	Streams []ffprobeStream `json:"streams"`
}

// ffprobeCheck verifies the stream actually decodes to a supported video track.
func ffWorkers(settings Settings) int {
	if settings.FFProbeWorkers > 0 {
		return settings.FFProbeWorkers
	}
	w := settings.Workers / 4
	if w < 16 {
		w = 16
	}
	if w > 48 {
		w = 48
	}
	return w
}

func probeTimeoutFF(t int) int {
	if t < 10 {
		return 10
	}
	return t
}

func ffprobeFilter(entries []Entry, timeoutSec, workers int, failures map[string]FailRec, mu *sync.Mutex) []Entry {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		fmt.Println("ffprobe not found, skipping decode validation")
		return entries
	}
	if workers < 1 {
		workers = 8
	}
	now := time.Now().UTC()
	var out []Entry
	var omu sync.Mutex
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, e := range entries {
		wg.Add(1)
		sem <- struct{}{}
		go func(item Entry) {
			defer wg.Done()
			defer func() { <-sem }()
			ok, reason := ffprobeCheck(item.URL, timeoutSec)
			if ok {
				omu.Lock()
				out = append(out, item)
				omu.Unlock()
				if failures != nil {
					mu.Lock()
					delete(failures, urlKey(item.URL))
					mu.Unlock()
				}
			} else if failures != nil {
				mu.Lock()
				rec := failures[urlKey(item.URL)]
				rec.Fails++
				rec.LastFail = now.Format(time.RFC3339)
				rec.NextTry = now.Add(6 * time.Hour).Format(time.RFC3339)
				rec.Reason = reason
				failures[urlKey(item.URL)] = rec
				mu.Unlock()
			}
		}(e)
	}
	wg.Wait()
	return out
}

func ffprobeCheck(raw string, timeoutSec int) (bool, string) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return true, "ffprobe-missing"
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()
	us := strconv.Itoa(timeoutSec * 1000000)
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-rw_timeout", us,
		"-analyzeduration", "3000000", "-probesize", "2000000",
		"-show_entries", "stream=codec_type,codec_name,profile,width,height",
		"-of", "json", raw)
	out, err := cmd.Output()
	if err != nil {
		return false, "ffprobe-failed"
	}
	var parsed ffprobeOut
	if err := json.Unmarshal(out, &parsed); err != nil {
		return false, "ffprobe-parse"
	}
	for _, s := range parsed.Streams {
		if s.CodecType != "video" {
			continue
		}
		switch s.CodecName {
		case "h264", "hevc", "mpeg2video", "mpeg4", "h263", "theora", "vp8":
		default:
			return false, "unsupported-codec:" + s.CodecName
		}
		if s.Width < 320 || s.Height < 180 {
			return false, "low-resolution"
		}
		return true, "ffprobe-ok"
	}
	return false, "no-video-stream"
}

func segmentURIs(playlist string) []string {
	var out []string
	if m := mapURIRe.FindStringSubmatch(playlist); len(m) > 1 {
		out = append(out, m[1])
	}
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") || !strings.Contains(line, ":") {
			out = append(out, line)
			if len(out) >= 3 {
				break
			}
		}
	}
	return out
}

// probeURL validates that real playable media can be fetched. It tries all
// master-playlist variants (highest bandwidth first) and up to 3 segments,
// plus a Range fallback for raw streams. Returns (ok, latency_ms, speed_kbps, reason).
func probeURL(raw string, client *http.Client, probeBytes int) (bool, int, float64, string) {
	body, status, ctype, elapsed, err := fetchSmall(raw, client, probeBytes, false)
	if err != nil {
		return false, 0, 0, "fetch: " + err.Error()
	}
	if status >= 400 {
		return false, 0, 0, fmt.Sprintf("http %d", status)
	}
	if len(body) == 0 {
		return false, 0, 0, "empty body"
	}
	latency := int(elapsed.Milliseconds())
	speed := float64(len(body)*8) / max(elapsed.Seconds(), 0.001) / 1000
	head := bytes.TrimSpace(body)
	text := string(body[:min(len(body), 8192)])

	if bytes.HasPrefix(head, []byte("#EXTM3U")) || bytes.Contains(body[:min(len(body), 2048)], []byte("#EXTINF")) {
		if isDRM(text) {
			return false, latency, speed, "DRM/SAMPLE-AES"
		}
		type plItem struct{ text, base string }
		var playlists []plItem
		playlists = append(playlists, plItem{text, raw})

		// HLS master playlist: try all variants by descending bandwidth
		if strings.Contains(text, "#EXT-X-STREAM-INF") {
			playlists = nil
			lines := strings.Split(text, "\n")
			type variant struct {
				bw  int
				uri string
			}
			var vs []variant
			audioOnly := true
			videoVariants := 0
			for i, line := range lines {
				if strings.HasPrefix(line, "#EXT-X-STREAM-INF") && i+1 < len(lines) {
					if strictCodecs {
						if m := codecsRe.FindStringSubmatch(line); len(m) > 1 {
							c := strings.ToLower(m[1])
							if strings.Contains(c, "av01") || strings.Contains(c, "vp09") {
								continue // AV1/VP9 often unsupported by TV boxes
							}
						}
					}
					videoVariants++
					bw := 0
					if m := bandwidthRe.FindStringSubmatch(line); len(m) > 1 {
						bw, _ = strconv.Atoi(m[1])
					}
					if !isAudioOnlyVariant(line) {
						audioOnly = false
					}
					vs = append(vs, variant{bw, strings.TrimSpace(lines[i+1])})
				}
			}
			if len(vs) == 0 && videoVariants == 0 {
				return false, latency, speed, "unsupported-codec"
			}
			if len(vs) == 0 {
				return false, latency, speed, "master without variant"
			}
			if audioOnly {
				return false, latency, speed, "audio-only"
			}
			sort.Slice(vs, func(i, j int) bool { return vs[i].bw > vs[j].bw })
			if len(vs) > 4 {
				vs = vs[:4] // cap extra requests on huge master playlists
			}
			for _, v := range vs {
				variant := urllibJoin(raw, v.uri)
				vbody, vstatus, _, _, verr := fetchSmall(variant, client, probeBytes, false)
				if verr == nil && vstatus < 400 && len(vbody) > 0 {
					playlists = append(playlists, plItem{string(vbody[:min(len(vbody), 8192)]), variant})
				}
			}
			if len(playlists) == 0 {
				return false, latency, speed, "variant fetch failed"
			}
		}

		for _, item := range playlists {
			if isDRM(item.text) {
				continue
			}
			if strings.Contains(item.text, "#EXT-X-ENDLIST") || strings.Contains(item.text, "#EXT-X-PLAYLIST-TYPE:VOD") {
				return false, latency, speed, "vod-loop"
			}
			if km := keyMethodRe.FindStringSubmatch(item.text); len(km) > 1 && strings.EqualFold(km[1], "AES-128") {
				if ku := keyURIRe.FindStringSubmatch(item.text); len(ku) > 1 {
					kbody, kstatus, _, _, kerr := fetchSmall(urllibJoin(item.base, ku[1]), client, 64, false)
					if kerr != nil || kstatus >= 400 || len(kbody) < 16 {
						return false, latency, speed, "key-fetch-failed"
					}
				}
			}
			segs := segmentURIs(item.text)
			if len(segs) == 0 {
				continue
			}
			for _, seg := range segs {
				segURL := urllibJoin(item.base, seg)
				sbody, sstatus, sctype, _, serr := fetchSmall(segURL, client, 4096, false)
				if serr == nil && sstatus < 400 && isMediaBytes(sbody, sctype) {
					return true, latency, speed, "hls-ok"
				}
			}
		}
		return false, latency, speed, "segment not playable"
	}

	if isMediaBytes(body, ctype) {
		return true, latency, speed, "raw-ok"
	}
	// Some raw TS servers require a Range header
	rbody, rstatus, rctype, _, rerr := fetchSmall(raw, client, probeBytes, true)
	if rerr == nil && rstatus < 400 && isMediaBytes(rbody, rctype) {
		return true, latency, speed, "raw-range-ok"
	}
	return false, latency, speed, "not media"
}

func urllibJoin(base, ref string) string {
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	return b.ResolveReference(u).String()
}

func max(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func writeM3U(path string, entries []Entry, generated, epgURL string) error {
	var b strings.Builder
	if epgURL != "" {
		fmt.Fprintf(&b, "#EXTM3U x-tvg-url=\"%s\"\n", epgURL)
	} else {
		b.WriteString("#EXTM3U\n")
	}
	fmt.Fprintf(&b, "#PLAYLIST: IPTV Canner\n#GENERATED_AT: %s\n", generated)
	for _, e := range entries {
		tvgID := e.TvgID
		if tvgID == "" {
			tvgID = normName(e.Display)
		}
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\"", tvgID, e.Display)
		if e.Logo != "" {
			fmt.Fprintf(&b, " tvg-logo=\"%s\"", e.Logo)
		}
		if e.Group != "" {
			fmt.Fprintf(&b, " group-title=\"%s\"", e.Group)
		}
		if e.Chno != "" {
			fmt.Fprintf(&b, " tvg-chno=\"%s\"", e.Chno)
		}
		fmt.Fprintf(&b, " x-source=\"%s\" x-latency=\"%d\" x-speed=\"%.1f\",%s\n%s\n",
			e.Source, e.Latency, e.Speed, e.Display, e.URL)
	}
	return os.WriteFile(path, []byte(b.String()), 0644)
}

func writeTXT(path string, entries []Entry, generated string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# 更新时间: %s\n# 由 iptvs-canner 自动合并去重生成\n", generated)
	cur := ""
	for _, e := range entries {
		if e.Group != cur {
			cur = e.Group
			fmt.Fprintf(&b, "%s,#genre#\n", cur)
		}
		fmt.Fprintf(&b, "%s,%s\n", e.Display, e.URL)
	}
	return os.WriteFile(path, []byte(b.String()), 0644)
}

func readJSON(path string, dst interface{}) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}), dst)
}

func writeJSON(path string, v interface{}) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}

func runProbeFile(path string, settings Settings, outDir string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	all := parseText(string(data), "local-probe", filepath.Base(path), 100)
	badURL := compilePatterns(settings.ExcludeURLPatterns)
	badGroup := compilePatterns(settings.ExcludeGroupPatterns)
	badName := compilePatterns(settings.ExcludeNamePatterns)
	byURL := map[string]Entry{}
	for _, e := range all {
		if matchAny(badURL, e.URL) || matchAny(badGroup, e.Group) || matchAny(badName, e.Display) {
			continue
		}
		k := urlKey(e.URL)
		if _, ok := byURL[k]; !ok {
			byURL[k] = e
		}
	}
	candidates := make([]Entry, 0, len(byURL))
	for _, e := range byURL {
		candidates = append(candidates, e)
	}
	if settings.MaxURLs > 0 && len(candidates) > settings.MaxURLs {
		candidates = candidates[:settings.MaxURLs]
	}
	fmt.Printf("[1/3] Probing %d unique URLs locally with %d workers ...\n", len(candidates), settings.Workers)
	client := &http.Client{Timeout: time.Duration(settings.ProbeTimeout) * time.Second}
	jobs := make(chan Entry)
	var mu sync.Mutex
	var alive []Entry
	var pw sync.WaitGroup
	for i := 0; i < settings.Workers; i++ {
		pw.Add(1)
		go func() {
			defer pw.Done()
			for e := range jobs {
				func() {
					defer func() { _ = recover() }()
					ok, latency, speed, _ := probeURL(e.URL, client, settings.ProbeBytes)
					if ok {
						e.Latency = latency
						e.Speed = speed
						mu.Lock()
						alive = append(alive, e)
						mu.Unlock()
					}
				}()
			}
		}()
	}
	for _, e := range candidates {
		jobs <- e
	}
	close(jobs)
	pw.Wait()
	if settings.FFProbe && len(alive) > 0 {
		fmt.Printf("[2b/3] FFProbe decode validation on %d HTTP-alive URLs ...\n", len(alive))
		alive = ffprobeFilter(alive, probeTimeoutFF(settings.ProbeTimeout), ffWorkers(settings), nil, nil)
	}

	byChannel := map[string]Entry{}
	for _, e := range alive {
		k := normName(e.Display)
		if k == "" {
			continue
		}
		if old, ok := byChannel[k]; !ok || e.Latency < old.Latency {
			byChannel[k] = e
		}
	}
	entries := make([]Entry, 0, len(byChannel))
	for _, e := range byChannel {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Group != entries[j].Group {
			return entries[i].Group < entries[j].Group
		}
		return entries[i].Display < entries[j].Display
	})

	generated := time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05 +08:00")
	_ = os.MkdirAll(outDir, 0755)
	fmt.Printf("[2/3] Writing %d alive channels (from %d probed) ...\n", len(entries), len(candidates))
	_ = writeM3U(filepath.Join(outDir, "live_cn.m3u"), entries, generated, settings.EPGURL)
	_ = writeTXT(filepath.Join(outDir, "live_cn.txt"), entries, generated)
	report := map[string]interface{}{
		"generated_at": generated, "source": path, "probed": len(candidates),
		"alive_urls": len(alive), "alive_channels": len(entries),
	}
	_ = writeJSON(filepath.Join(outDir, "report_cn.json"), report)
	fmt.Printf("[3/3] Done: %d/%d URLs alive, %d channels\n", len(alive), len(candidates), len(entries))
	return nil
}

func main() {
	configDir := flag.String("config", "config", "config directory")
	outDir := flag.String("out", "output", "output directory")
	stateDir := flag.String("state", "state", "state directory")
	cacheDir := flag.String("cache", ".cache/repos", "git cache directory")
	depth := flag.Int("depth", 0, "shallow clone depth (overrides settings)")
	workers := flag.Int("workers", 0, "probe concurrency (overrides settings)")
	maxURLs := flag.Int("max-urls", 0, "max unique URLs to probe (0 = all)")
	probe := flag.Bool("probe", false, "enable live HTTP speed test (overrides settings)")
	noProbe := flag.Bool("no-probe", false, "disable live HTTP speed test")
	repoFilter := flag.String("repos", "", "comma separated substring filter for repo names")
	interval := flag.Float64("interval", 0, "hours between runs (0 = run once, for Docker)")
	probeFile := flag.String("probe-file", "", "probe an existing M3U/TXT locally and write live_cn.m3u (no git clone)")
	noFailCache := flag.Bool("no-failcache", false, "ignore failure cooldown cache and probe all URLs")
	checkURL := flag.String("check-url", "", "diagnose a single stream URL (status, headers, segment)")
	flag.Parse()

	var rf ReposFile
	if err := readJSON(filepath.Join(*configDir, "repos.json"), &rf); err != nil {
		log.Fatalf("read repos.json: %v", err)
	}
	settings := Settings{Depth: 40, Workers: 64, Probe: false, ProbeTimeout: 5, ProbeBytes: 16384, MaxURLs: 20000, StrictCodecs: true}
	_ = readJSON(filepath.Join(*configDir, "settings.json"), &settings)
	strictCodecs = settings.StrictCodecs
	if *depth > 0 {
		settings.Depth = *depth
	}
	if *workers > 0 {
		settings.Workers = *workers
	}
	if *maxURLs > 0 {
		settings.MaxURLs = *maxURLs
	}
	if *probe {
		settings.Probe = true
	}
	if *noProbe {
		settings.Probe = false
	}

	if *checkURL != "" {
		client := &http.Client{Timeout: time.Duration(settings.ProbeTimeout) * time.Second}
		body, status, ctype, elapsed, err := fetchSmall(*checkURL, client, settings.ProbeBytes, false)
		fmt.Printf("URL: %s\nHTTP: %d  Content-Type: %s  Time: %v  Err: %v\n", *checkURL, status, ctype, elapsed, err)
		if len(body) > 0 {
			preview := string(body[:min(len(body), 400)])
			fmt.Printf("Body preview:\n%s\n", preview)
		}
		ok, latency, speed, reason := probeURL(*checkURL, client, settings.ProbeBytes)
		fmt.Printf("Probe: ok=%v latency=%dms speed=%.1fKB/s reason=%s\n", ok, latency, speed, reason)
		if ok && settings.FFProbe {
			ffOK, ffReason := ffprobeCheck(*checkURL, settings.ProbeTimeout)
			fmt.Printf("FFProbe: ok=%v reason=%s\n", ffOK, ffReason)
		}
		return
	}

	if *probeFile != "" {
		if err := runProbeFile(*probeFile, settings, *outDir); err != nil {
			log.Fatalf("probe-file: %v", err)
		}
		return
	}

	var filters []string
	if *repoFilter != "" {
		for _, s := range strings.Split(*repoFilter, ",") {
			if s = strings.TrimSpace(s); s != "" {
				filters = append(filters, strings.ToLower(s))
			}
		}
	}
	var repos []RepoConfig
	for _, r := range rf.Repos {
		if !r.Enabled {
			continue
		}
		if len(filters) > 0 {
			matched := false
			for _, f := range filters {
				if strings.Contains(strings.ToLower(r.Name), f) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		repos = append(repos, r)
	}
	if len(repos) == 0 {
		log.Fatal("no enabled repos")
	}

	stateFile := filepath.Join(*stateDir, "state.json")
	failFile := filepath.Join(*stateDir, "failures.json")
	failures := map[string]FailRec{}
	if !*noFailCache {
		_ = readJSON(failFile, &failures)
	}
	for {
		prev := State{Repos: map[string]RepoSt{}, Channels: map[string]string{}}
		_ = readJSON(stateFile, &prev)

		fmt.Printf("[1/4] Cloning %d repos (depth=%d, probe=%v) ...\n", len(repos), settings.Depth, settings.Probe)
		results := make([]RepoResult, len(repos))
		sem := make(chan struct{}, min(6, len(repos)))
		var wg sync.WaitGroup
		for i, r := range repos {
			wg.Add(1)
			sem <- struct{}{}
			go func(idx int, item RepoConfig) {
				defer wg.Done()
				defer func() { <-sem }()
				results[idx] = loadRepo(item, *cacheDir, settings.Depth)
				res := results[idx]
				state := "same"
				if prev.Repos[res.Name].SHA != res.SHA {
					state = "CHANGED"
				}
				fmt.Printf("  %s: sha=%.8s files=%d/%d entries=%d git=%s err=%s\n",
					res.Name, res.SHA, res.SelectedFiles, res.CandidateFiles, res.RawEntries, state, res.Error)
			}(i, r)
		}
		wg.Wait()

		sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
		sort.SliceStable(results, func(i, j int) bool {
			pi, pj := 0, 0
			for _, r := range repos {
				if r.Name == results[i].Name {
					pi = r.Priority
				}
				if r.Name == results[j].Name {
					pj = r.Priority
				}
			}
			return pi > pj
		})

		byURL := map[string]Entry{}
		for _, res := range results {
			for _, e := range res.entries {
				k := urlKey(e.URL)
				if _, ok := byURL[k]; !ok {
					byURL[k] = e
				}
			}
		}

		badURL := compilePatterns(settings.ExcludeURLPatterns)
		badGroup := compilePatterns(settings.ExcludeGroupPatterns)
		badName := compilePatterns(settings.ExcludeNamePatterns)
		candidates := make([]Entry, 0, len(byURL))
		for _, e := range byURL {
			if matchAny(badURL, e.URL) || matchAny(badGroup, e.Group) || matchAny(badName, e.Display) {
				continue
			}
			candidates = append(candidates, e)
		}
		if settings.MaxURLs > 0 && len(candidates) > settings.MaxURLs {
			sort.Slice(candidates, func(i, j int) bool { return candidates[i].Priority > candidates[j].Priority })
			candidates = candidates[:settings.MaxURLs]
		}

		// Unfiltered list: every unique upstream URL, no channel collapse and no speed filter
		allEntries := make([]Entry, len(candidates))
		copy(allEntries, candidates)
		sort.Slice(allEntries, func(i, j int) bool {
			if allEntries[i].Group != allEntries[j].Group {
				return allEntries[i].Group < allEntries[j].Group
			}
			if allEntries[i].Display != allEntries[j].Display {
				return allEntries[i].Display < allEntries[j].Display
			}
			return allEntries[i].URL < allEntries[j].URL
		})
		allChannelNames := map[string]bool{}
		for _, e := range allEntries {
			if k := normName(e.Display); k != "" {
				allChannelNames[k] = true
			}
		}

		var alive []Entry
		probedCount, skippedCached := 0, 0
		if settings.Probe {
			now := time.Now().UTC()
			toProbe := make([]Entry, 0, len(candidates))
			for _, e := range candidates {
				k := urlKey(e.URL)
				if rec, ok := failures[k]; ok && !*noFailCache {
					if next, err := time.Parse(time.RFC3339, rec.NextTry); err == nil && now.Before(next) {
						skippedCached++
						continue
					}
				}
				toProbe = append(toProbe, e)
			}
			probedCount = len(toProbe)
			fmt.Printf("[2/4] Probing %d unique URLs (%d skipped by failure cache) with %d workers ...\n",
				probedCount, skippedCached, settings.Workers)
			client := &http.Client{Timeout: time.Duration(settings.ProbeTimeout) * time.Second}
			jobs := make(chan Entry)
			var mu sync.Mutex
			var pw sync.WaitGroup
			for i := 0; i < settings.Workers; i++ {
				pw.Add(1)
				go func() {
					defer pw.Done()
					for e := range jobs {
						func() {
							defer func() {
								if r := recover(); r != nil {
									mu.Lock()
									failures[urlKey(e.URL)] = FailRec{Fails: 1, NextTry: time.Now().UTC().Add(6 * time.Hour).Format(time.RFC3339)}
									mu.Unlock()
								}
							}()
							ok, latency, speed, reason := probeURL(e.URL, client, settings.ProbeBytes)
							k := urlKey(e.URL)
							mu.Lock()
							if ok {
								e.Latency = latency
								e.Speed = speed
								alive = append(alive, e)
								delete(failures, k)
							} else {
								rec := failures[k]
								rec.Fails++
								rec.LastFail = now.Format(time.RFC3339)
								rec.Reason = reason
								hours := 6 * (1 << min(rec.Fails-1, 4)) // 6h,12h,24h,48h,96h
								if hours > 96 {
									hours = 96
								}
								rec.NextTry = now.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339)
								failures[k] = rec
							}
							mu.Unlock()
						}()
					}
				}()
			}
			for _, e := range toProbe {
				jobs <- e
			}
			close(jobs)
			pw.Wait()
			if settings.FFProbe && len(alive) > 0 {
				fmt.Printf("[2b/4] FFProbe decode validation on %d HTTP-alive URLs ...\n", len(alive))
				alive = ffprobeFilter(alive, probeTimeoutFF(settings.ProbeTimeout), ffWorkers(settings), failures, &mu)
			}
			if !*noFailCache {
				_ = writeJSON(failFile, failures)
			}
		} else {
			alive = candidates
		}

		byChannel := map[string]Entry{}
		for _, e := range alive {
			k := normName(e.Display)
			if k == "" {
				continue
			}
			if old, ok := byChannel[k]; !ok || e.Latency < old.Latency || e.Priority > old.Priority {
				byChannel[k] = e
			}
		}
		entries := make([]Entry, 0, len(byChannel))
		for _, e := range byChannel {
			entries = append(entries, e)
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].Group != entries[j].Group {
				return entries[i].Group < entries[j].Group
			}
			return entries[i].Display < entries[j].Display
		})

		generated := time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05 +08:00")
		_ = os.MkdirAll(*outDir, 0755)
		_ = os.MkdirAll(*stateDir, 0755)
		fmt.Printf("[3/4] Writing %d all + %d filtered channels ...\n", len(allEntries), len(entries))
		_ = writeM3U(filepath.Join(*outDir, "live_all.m3u"), allEntries, generated, settings.EPGURL)
		_ = writeTXT(filepath.Join(*outDir, "live_all.txt"), allEntries, generated)
		_ = writeM3U(filepath.Join(*outDir, "live.m3u"), entries, generated, settings.EPGURL)
		_ = writeTXT(filepath.Join(*outDir, "live.txt"), entries, generated)

		cur := map[string]string{}
		for k, e := range byChannel {
			cur[k] = e.URL
		}
		var added, removed []string
		for k := range cur {
			if _, ok := prev.Channels[k]; !ok {
				added = append(added, k)
			}
		}
		for k := range prev.Channels {
			if _, ok := cur[k]; !ok {
				removed = append(removed, k)
			}
		}
		sort.Strings(added)
		sort.Strings(removed)

		var changedRepos []string
		for _, r := range results {
			if r.SHA != "" && prev.Repos[r.Name].SHA != r.SHA {
				changedRepos = append(changedRepos, r.Name)
			}
		}

		var cb strings.Builder
		fmt.Fprintf(&cb, "# 变更日志 %s\n- 有提交更新的仓库：%s\n- 新增频道：%d，移除频道：%d\n\n## 新增\n",
			generated, strings.Join(changedRepos, ", "), len(added), len(removed))
		for i, n := range added {
			if i >= 200 {
				break
			}
			fmt.Fprintf(&cb, "- %s\n", n)
		}
		cb.WriteString("\n## 移除\n")
		for i, n := range removed {
			if i >= 200 {
				break
			}
			fmt.Fprintf(&cb, "- %s\n", n)
		}
		_ = os.WriteFile(filepath.Join(*outDir, "changes.md"), []byte(cb.String()), 0644)

		rawTotal := 0
		for _, r := range results {
			rawTotal += r.RawEntries
		}
		report := Report{
			GeneratedAt: generated, Probe: settings.Probe, Repos: results, RawEntries: rawTotal,
			UniqueURLs: len(candidates), Probed: probedCount, SkippedCached: skippedCached,
			AllChannels: len(allChannelNames), Channels: len(entries),
			ChangedRepos: changedRepos, AddedChannels: len(added), RemovedChannels: len(removed),
		}
		reasons := map[string]int{}
		for _, rec := range failures {
			r := rec.Reason
			if r == "" {
				r = "unknown"
			}
			if strings.HasPrefix(r, "fetch: ") {
				r = "network-error"
			}
			reasons[r]++
		}
		report.FailureReasons = reasons
		_ = writeJSON(filepath.Join(*outDir, "report.json"), report)

		newState := State{
			GeneratedAt: generated,
			Repos:       map[string]RepoSt{},
			Channels:    cur,
		}
		for _, r := range results {
			newState.Repos[r.Name] = RepoSt{SHA: r.SHA, Files: r.Files}
		}
		_ = writeJSON(stateFile, newState)

		fmt.Printf("[4/4] Done: raw=%d uniqueURLs=%d probed=%d skippedCached=%d channels=%d changedRepos=%d +%d/-%d\n",
			rawTotal, len(candidates), probedCount, skippedCached, len(entries), len(changedRepos), len(added), len(removed))
		if *interval <= 0 {
			break
		}
		fmt.Printf("Sleeping %.2f hours until next run ...\n", *interval)
		time.Sleep(time.Duration(*interval * float64(time.Hour)))
	}
}
