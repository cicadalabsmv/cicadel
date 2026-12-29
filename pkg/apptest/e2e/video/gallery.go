package video

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
)

// GenerateGallery reads manifestPath, renders a self-contained static HTML
// review gallery, writes <outDir>/index.html atomically, and returns the file path.
func GenerateGallery(manifestPath, outDir string) (string, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", fmt.Errorf("video: read manifest %s: %w", manifestPath, err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", fmt.Errorf("video: parse manifest %s: %w", manifestPath, err)
	}
	if strings.TrimSpace(outDir) == "" {
		outDir = filepath.Dir(manifestPath)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("video: create gallery dir: %w", err)
	}
	htmlBytes, err := RenderGalleryHTML(m)
	if err != nil {
		return "", err
	}
	indexPath := filepath.Join(outDir, "index.html")
	tmp := indexPath + ".tmp"
	if err := os.WriteFile(tmp, htmlBytes, 0o644); err != nil {
		return "", fmt.Errorf("video: write gallery temp file: %w", err)
	}
	if err := os.Rename(tmp, indexPath); err != nil {
		return "", fmt.Errorf("video: publish gallery index: %w", err)
	}
	return indexPath, nil
}

// RenderGalleryHTML renders a self-contained static HTML review gallery for manifest.
// The output has zero external CDN dependencies and escapes all embedded data safely.
func RenderGalleryHTML(manifest Manifest) ([]byte, error) {
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("video: marshal gallery manifest: %w", err)
	}
	// Escape '</' so embedded JSON can never close the <script> element.
	safeJSON := strings.ReplaceAll(string(manifestJSON), "</", `<\/`)

	totalChapters := 0
	for _, r := range manifest.Reels {
		totalChapters += len(r.Chapters)
	}
	generatedLabel := ""
	if !manifest.GeneratedAt.IsZero() {
		generatedLabel = manifest.GeneratedAt.UTC().Format("2006-01-02 15:04 UTC")
	}

	data := struct {
		Manifest       Manifest
		ManifestJSON   template.JS
		TotalReels     int
		TotalChapters  int
		GeneratedLabel string
	}{
		Manifest:       manifest,
		ManifestJSON:   template.JS(safeJSON),
		TotalReels:     len(manifest.Reels),
		TotalChapters:  totalChapters,
		GeneratedLabel: generatedLabel,
	}

	var buf bytes.Buffer
	if err := galleryTmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("video: render gallery HTML: %w", err)
	}
	return buf.Bytes(), nil
}

var galleryTmpl = template.Must(template.New("gallery").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Cicadel Workflow E2E Review Gallery</title>
<style>
:root {
  --bg: #0b1120;
  --surface: #111827;
  --surface-2: #1e293b;
  --border: #263449;
  --ink: #f8fafc;
  --ink-muted: #94a3b8;
  --accent: #6366f1;
  --accent-soft: rgba(99, 102, 241, 0.16);
  --sky: #38bdf8;
  --emerald: #10b981;
  --radius: 12px;
}
* { box-sizing: border-box; }
body {
  margin: 0;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Inter, Helvetica, Arial, sans-serif;
  background: var(--bg);
  color: var(--ink);
  line-height: 1.5;
}
header {
  border-bottom: 1px solid var(--border);
  background: var(--surface);
  padding: 18px 24px;
}
.header-inner {
  max-width: 1360px;
  margin: 0 auto;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}
h1 {
  margin: 0;
  font-size: 1.25rem;
  font-weight: 600;
  letter-spacing: -0.01em;
}
.summary {
  font-size: 0.875rem;
  color: var(--ink-muted);
}
main {
  max-width: 1360px;
  margin: 0 auto;
  padding: 20px 24px 48px;
}
.tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 20px;
}
.tab-btn {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 9px 14px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface);
  color: var(--ink);
  font-size: 0.875rem;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, border-color 0.15s ease;
}
.tab-btn:hover { background: var(--surface-2); }
.tab-btn[aria-selected="true"] {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: #e0e7ff;
}
.pill {
  font-size: 0.75rem;
  color: var(--ink-muted);
  background: rgba(148, 163, 184, 0.12);
  padding: 2px 8px;
  border-radius: 999px;
}
.layout {
  display: grid;
  grid-template-columns: minmax(0, 1.65fr) minmax(300px, 1fr);
  gap: 20px;
  align-items: start;
}
@media (max-width: 960px) {
  .layout { grid-template-columns: 1fr; }
}
.player-card, .chapters-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  overflow: hidden;
}
.video-wrap {
  background: #020617;
  aspect-ratio: 16 / 10;
  display: flex;
  align-items: center;
  justify-content: center;
}
video {
  width: 100%;
  height: 100%;
  max-height: 70vh;
  display: block;
  background: #020617;
}
.player-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px 12px;
  padding: 12px 16px;
  border-top: 1px solid var(--border);
  border-bottom: 1px solid var(--border);
  background: rgba(30, 41, 59, 0.45);
}
.nav-btns { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
.control-right { display: flex; flex-wrap: wrap; gap: 10px; align-items: center; }
.speed-group {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface);
}
.speed-btn {
  padding: 4px 7px;
  border-radius: 6px;
  border: 0;
  background: transparent;
  color: var(--ink-muted);
  font-size: 0.76rem;
  font-weight: 500;
  cursor: pointer;
}
.speed-btn:hover { color: var(--ink); background: rgba(148, 163, 184, 0.12); }
.speed-btn.active {
  background: var(--accent-soft);
  color: #e0e7ff;
}
.btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 7px 12px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--surface-2);
  color: var(--ink);
  font-size: 0.85rem;
  font-weight: 500;
  text-decoration: none;
  cursor: pointer;
}
.btn:hover:not(:disabled) { border-color: var(--accent); }
.btn:disabled { opacity: 0.45; cursor: not-allowed; }
.chapter-detail {
  padding: 16px;
}
.chapter-detail h2 {
  margin: 0 0 6px;
  font-size: 1.05rem;
  font-weight: 600;
}
.story {
  margin: 0 0 12px;
  color: #cbd5e1;
  font-size: 0.92rem;
}
.meta-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 0.8rem;
  color: var(--ink-muted);
  margin-bottom: 12px;
}
.meta-chip {
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: 6px;
  padding: 3px 8px;
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}
.steps-list {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 8px;
}
.step-btn {
  border: 1px solid rgba(56, 189, 248, 0.35);
  background: rgba(56, 189, 248, 0.08);
  color: #bae6fd;
  border-radius: 6px;
  padding: 4px 9px;
  font-size: 0.8rem;
  cursor: pointer;
}
.step-btn:hover { background: rgba(56, 189, 248, 0.2); }
.chapters-header {
  padding: 14px 16px;
  border-bottom: 1px solid var(--border);
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.chapters-header h2 {
  margin: 0;
  font-size: 0.95rem;
  font-weight: 600;
}
.chapter-list {
  list-style: none;
  margin: 0;
  padding: 8px;
  max-height: 75vh;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.chapter-item {
  width: 100%;
  text-align: left;
  border: 1px solid transparent;
  background: transparent;
  color: var(--ink);
  border-radius: 10px;
  padding: 10px;
  cursor: pointer;
  display: grid;
  grid-template-columns: 92px minmax(0, 1fr);
  gap: 12px;
  align-items: start;
}
.chapter-item:hover { background: rgba(30, 41, 59, 0.65); }
.chapter-item.active {
  background: var(--accent-soft);
  border-color: var(--accent);
}
.chapter-thumb {
  width: 92px;
  height: 58px;
  object-fit: cover;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: #020617;
}
.chapter-title {
  font-size: 0.88rem;
  font-weight: 600;
  margin: 0 0 3px;
}
.chapter-story {
  font-size: 0.8rem;
  color: var(--ink-muted);
  margin: 0 0 4px;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.chapter-time {
  font-size: 0.75rem;
  color: var(--sky);
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}
.empty-state {
  background: var(--surface);
  border: 1px dashed var(--border);
  border-radius: var(--radius);
  padding: 40px 24px;
  text-align: center;
  color: var(--ink-muted);
}
</style>
</head>
<body>
<header>
  <div class="header-inner">
    <h1>Workflow E2E Review Gallery</h1>
    <div class="summary">{{.TotalReels}} reel(s) · {{.TotalChapters}} chapter(s){{if .GeneratedLabel}} · Generated {{.GeneratedLabel}}{{end}}</div>
  </div>
</header>
<main>
  {{if eq .TotalReels 0}}
  <div class="empty-state">
    <p>No recorded workflow reels found in manifest.json.</p>
  </div>
  {{else}}
  <div class="tabs" id="role-tabs" role="tablist" aria-label="Role reels"></div>
  <div class="layout">
    <section class="player-card" aria-label="Video player">
      <div class="video-wrap">
        <video id="reel-video" controls playsinline preload="metadata"></video>
      </div>
      <div class="player-controls">
        <div class="nav-btns">
          <button type="button" class="btn" id="prev-chapter">Previous Chapter</button>
          <button type="button" class="btn" id="next-chapter">Next Chapter</button>
          <a class="btn" id="download-mp4" download>Download MP4</a>
        </div>
        <div class="control-right">
          <div class="speed-group" id="speed-controls" role="group" aria-label="Playback speed">
            <button type="button" class="speed-btn" data-rate="0.5">0.5x</button>
            <button type="button" class="speed-btn" data-rate="0.75">0.75x</button>
            <button type="button" class="speed-btn active" data-rate="1">1x</button>
            <button type="button" class="speed-btn" data-rate="1.25">1.25x</button>
            <button type="button" class="speed-btn" data-rate="1.5">1.5x</button>
            <button type="button" class="speed-btn" data-rate="2">2x</button>
          </div>
          <div class="summary" id="active-progress"></div>
        </div>
      </div>
      <div class="chapter-detail">
        <h2 id="active-title"></h2>
        <p class="story" id="active-story"></p>
        <div class="meta-row" id="active-meta"></div>
        <div class="steps-list" id="active-steps"></div>
      </div>
    </section>
    <aside class="chapters-card" aria-label="Chapters">
      <div class="chapters-header">
        <h2 id="chapters-heading">Chapters</h2>
        <span class="pill" id="reel-duration"></span>
      </div>
      <ul class="chapter-list" id="chapter-list"></ul>
    </aside>
  </div>
  {{end}}
</main>
<script id="cicadel-manifest" type="application/json">{{.ManifestJSON}}</script>
<script>
(function() {
  const el = document.getElementById('cicadel-manifest');
  if (!el) return;
  const manifest = JSON.parse(el.textContent || '{"reels":[]}');
  const reels = Array.isArray(manifest.reels) ? manifest.reels : [];
  if (reels.length === 0) return;

  const tabsEl = document.getElementById('role-tabs');
  const videoEl = document.getElementById('reel-video');
  const chapterListEl = document.getElementById('chapter-list');
  const prevBtn = document.getElementById('prev-chapter');
  const nextBtn = document.getElementById('next-chapter');
  const downloadEl = document.getElementById('download-mp4');
  const speedControlsEl = document.getElementById('speed-controls');
  const progressEl = document.getElementById('active-progress');
  const titleEl = document.getElementById('active-title');
  const storyEl = document.getElementById('active-story');
  const metaEl = document.getElementById('active-meta');
  const stepsEl = document.getElementById('active-steps');
  const durationEl = document.getElementById('reel-duration');
  const chaptersHeadingEl = document.getElementById('chapters-heading');

  let currentReelIdx = 0;
  let currentChapterIdx = 0;
  let currentPlaybackRate = 1;

  function applyPlaybackRate(rate) {
    currentPlaybackRate = rate;
    videoEl.playbackRate = rate;
    if (speedControlsEl) {
      Array.from(speedControlsEl.querySelectorAll('.speed-btn')).forEach((btn) => {
        btn.classList.toggle('active', Number(btn.dataset.rate) === rate);
      });
    }
  }

  function fmtMS(ms) {
    const totalSec = Math.max(0, Math.floor((ms || 0) / 1000));
    const m = Math.floor(totalSec / 60);
    const s = totalSec % 60;
    return String(m).padStart(2, '0') + ':' + String(s).padStart(2, '0');
  }

  function renderTabs() {
    tabsEl.textContent = '';
    reels.forEach((reel, idx) => {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'tab-btn';
      btn.setAttribute('role', 'tab');
      btn.setAttribute('aria-selected', idx === currentReelIdx ? 'true' : 'false');

      const label = document.createElement('span');
      label.textContent = reel.viewport && reel.viewport !== 'desktop'
        ? reel.role + ' (' + reel.viewport + ')'
        : reel.role;
      btn.appendChild(label);

      const pill = document.createElement('span');
      pill.className = 'pill';
      const count = (reel.chapters || []).length;
      pill.textContent = count + ' ch · ' + fmtMS(reel.duration_ms);
      btn.appendChild(pill);

      btn.addEventListener('click', () => selectReel(idx));
      tabsEl.appendChild(btn);
    });
  }

  function renderChapters(reel) {
    chapterListEl.textContent = '';
    const chapters = reel.chapters || [];
    chaptersHeadingEl.textContent = 'Chapters (' + chapters.length + ')';
    durationEl.textContent = fmtMS(reel.duration_ms);

    chapters.forEach((ch, idx) => {
      const li = document.createElement('li');
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'chapter-item' + (idx === currentChapterIdx ? ' active' : '');
      btn.dataset.chapterIdx = String(idx);

      const img = document.createElement('img');
      img.className = 'chapter-thumb';
      img.alt = (ch.workflow_id || '') + ' ' + (ch.title || '');
      if (ch.poster_path) img.src = ch.poster_path;
      btn.appendChild(img);

      const body = document.createElement('div');
      const title = document.createElement('div');
      title.className = 'chapter-title';
      title.textContent = ch.workflow_id ? (ch.workflow_id + ' · ' + ch.title) : ch.title;
      body.appendChild(title);

      if (ch.story) {
        const story = document.createElement('div');
        story.className = 'chapter-story';
        story.textContent = ch.story;
        body.appendChild(story);
      }

      const time = document.createElement('div');
      time.className = 'chapter-time';
      time.textContent = fmtMS(ch.start_ms) + ' – ' + fmtMS(ch.end_ms);
      body.appendChild(time);

      btn.appendChild(body);
      btn.addEventListener('click', () => seekToChapter(idx, true));
      li.appendChild(btn);
      chapterListEl.appendChild(li);
    });
  }

  function renderActiveChapter(reel, idx) {
    const chapters = reel.chapters || [];
    currentChapterIdx = idx;
    const ch = chapters[idx];

    Array.from(chapterListEl.querySelectorAll('.chapter-item')).forEach((item, i) => {
      item.classList.toggle('active', i === idx);
    });

    prevBtn.disabled = idx <= 0;
    nextBtn.disabled = idx >= chapters.length - 1;
    progressEl.textContent = chapters.length > 0 ? ('Chapter ' + (idx + 1) + ' of ' + chapters.length) : '';

    if (!ch) {
      titleEl.textContent = '';
      storyEl.textContent = '';
      metaEl.textContent = '';
      stepsEl.textContent = '';
      return;
    }

    titleEl.textContent = ch.workflow_id ? (ch.workflow_id + ' · ' + ch.title) : ch.title;
    storyEl.textContent = ch.story || '';

    metaEl.textContent = '';
    const chips = [
      ch.role ? 'role: ' + ch.role : '',
      ch.module ? 'module: ' + ch.module : '',
      ch.spec_file ? 'spec: ' + ch.spec_file : '',
      ch.lifecycle_chain ? 'chain: ' + ch.lifecycle_chain : ''
    ].filter(Boolean);
    chips.forEach((text) => {
      const span = document.createElement('span');
      span.className = 'meta-chip';
      span.textContent = text;
      metaEl.appendChild(span);
    });

    stepsEl.textContent = '';
    (ch.steps || []).forEach((st) => {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'step-btn';
      btn.textContent = fmtMS((ch.start_ms || 0) + (st.offset_ms || 0)) + ' · ' + st.caption;
      btn.addEventListener('click', () => {
        const target = ((ch.start_ms || 0) + (st.offset_ms || 0)) / 1000;
        videoEl.currentTime = target;
        videoEl.play().catch(() => {});
      });
      stepsEl.appendChild(btn);
    });
  }

  function seekToChapter(idx, autoPlay) {
    const reel = reels[currentReelIdx];
    const chapters = reel.chapters || [];
    if (idx < 0 || idx >= chapters.length) return;
    const ch = chapters[idx];
    videoEl.currentTime = (ch.start_ms || 0) / 1000;
    renderActiveChapter(reel, idx);
    if (autoPlay) {
      videoEl.play().catch(() => {});
    }
  }

  function selectReel(idx) {
    currentReelIdx = idx;
    currentChapterIdx = 0;
    const reel = reels[idx];
    renderTabs();
    videoEl.pause();
    videoEl.poster = reel.poster_path || '';
    videoEl.src = reel.video_path || '';
    videoEl.load();
    applyPlaybackRate(currentPlaybackRate);
    if (downloadEl) {
      downloadEl.href = reel.video_path || '#';
      const fileName = (reel.video_path || 'reel.mp4').split('/').pop();
      downloadEl.setAttribute('download', fileName);
    }
    renderChapters(reel);
    renderActiveChapter(reel, 0);
  }

  prevBtn.addEventListener('click', () => seekToChapter(currentChapterIdx - 1, true));
  nextBtn.addEventListener('click', () => seekToChapter(currentChapterIdx + 1, true));

  if (speedControlsEl) {
    speedControlsEl.addEventListener('click', (e) => {
      const btn = e.target.closest('.speed-btn');
      if (!btn) return;
      const rate = Number(btn.dataset.rate);
      if (rate > 0) applyPlaybackRate(rate);
    });
  }

  videoEl.addEventListener('loadedmetadata', () => {
    videoEl.playbackRate = currentPlaybackRate;
  });

  document.addEventListener('keydown', (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    const tag = e.target && e.target.tagName ? e.target.tagName.toUpperCase() : '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target && e.target.isContentEditable)) {
      return;
    }
    if (e.code === 'Space' || e.key === ' ') {
      e.preventDefault();
      if (videoEl.paused) {
        videoEl.play().catch(() => {});
      } else {
        videoEl.pause();
      }
    } else if (e.key === '[') {
      e.preventDefault();
      seekToChapter(currentChapterIdx - 1, true);
    } else if (e.key === ']') {
      e.preventDefault();
      seekToChapter(currentChapterIdx + 1, true);
    }
  });

  videoEl.addEventListener('timeupdate', () => {
    const reel = reels[currentReelIdx];
    const chapters = reel.chapters || [];
    const ms = videoEl.currentTime * 1000;
    for (let i = chapters.length - 1; i >= 0; i--) {
      if (ms >= (chapters[i].start_ms || 0) - 100) {
        if (i !== currentChapterIdx) {
          renderActiveChapter(reel, i);
        }
        break;
      }
    }
  });

  selectReel(0);
})();
</script>
</body>
</html>
`))
