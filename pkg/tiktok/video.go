package tiktok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"download_bot/pkg/interfaces"

	html "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// ErrVideoNotFound is returned when the TikTok page has no usable video data.
var ErrVideoNotFound = errors.New("tiktok: video data not found")

type tiktokPage struct {
	DefaultScope struct {
		VideoDetail struct {
			ItemInfo struct {
				ItemStruct *itemStruct `json:"itemStruct"`
			} `json:"itemInfo"`
		} `json:"webapp.video-detail"`
	} `json:"__DEFAULT_SCOPE__"`
}

type itemStruct struct {
	ID     string `json:"id"`
	Author struct {
		UniqueID string `json:"uniqueId"`
	} `json:"author"`
	Video *struct {
		Width       float64 `json:"width"`
		Height      float64 `json:"height"`
		Duration    float64 `json:"duration"`
		OriginCover string  `json:"originCover"`
		PlayAddr    string  `json:"playAddr"`
	} `json:"video"`
	Music *struct {
		PlayURL    string  `json:"playUrl"`
		AuthorName string  `json:"authorName"`
		Title      string  `json:"title"`
		Duration   float64 `json:"duration"`
	} `json:"music"`
}

type TiktokVideo struct {
	width       float64
	height      float64
	duration    float64
	service     *TiktokService
	baseURL     string
	html        *html.Node
	videoID     string
	videoLink   string
	videoName   string
	videoPath   string
	thumbLink   string
	thumbName   string
	thumbPath   string
	soundLink   string
	soundName   string
	soundPath   string
	performer   string
	title       string
	soundDur    float64
	downloadDir string
}

func NewTiktokVideo(service *TiktokService, rawURL string) interfaces.VideoObject {
	return &TiktokVideo{service: service, baseURL: rawURL}
}

func (tv *TiktokVideo) GetServiceName() string {
	return tv.service.Name
}

func (tv *TiktokVideo) GetHTML() error {
	ctx, cancel := context.WithTimeout(context.Background(), pageRequestTimeout)
	defer cancel()

	page, err := tv.service.FetchPage(ctx, tv.baseURL)
	if err != nil {
		return fmt.Errorf("tiktok: fetch page: %w", err)
	}

	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return fmt.Errorf("tiktok: parse page: %w", err)
	}
	tv.html = doc
	return nil
}

func (tv *TiktokVideo) GetVideoInfo() error {
	if tv.html == nil {
		return errors.New("tiktok: page is not loaded")
	}

	var payload string
	for n := range tv.html.Descendants() {
		if n.Type != html.ElementNode || n.DataAtom != atom.Script {
			continue
		}
		for _, a := range n.Attr {
			if a.Key == "id" && a.Val == "__UNIVERSAL_DATA_FOR_REHYDRATION__" {
				if n.FirstChild != nil {
					payload = n.FirstChild.Data
				}
				break
			}
		}
		if payload != "" {
			break
		}
	}
	if payload == "" {
		return fmt.Errorf("%w: page data script not found", ErrVideoNotFound)
	}

	var page tiktokPage
	if err := json.Unmarshal([]byte(payload), &page); err != nil {
		return fmt.Errorf("tiktok: decode page data: %w", err)
	}

	item := page.DefaultScope.VideoDetail.ItemInfo.ItemStruct
	if item == nil || item.Video == nil {
		return fmt.Errorf("%w: itemStruct or video is missing", ErrVideoNotFound)
	}

	id := strings.TrimSpace(item.ID)
	author := strings.TrimSpace(item.Author.UniqueID)
	if id == "" || author == "" {
		return fmt.Errorf("%w: video id or author is missing", ErrVideoNotFound)
	}

	playAddr := strings.TrimSpace(item.Video.PlayAddr)
	if playAddr == "" {
		return fmt.Errorf("%w: playAddr is empty", ErrVideoNotFound)
	}
	if _, err := tv.service.parseAllowedURL(playAddr, true); err != nil {
		return fmt.Errorf("%w: playAddr: %v", ErrVideoNotFound, err)
	}

	name := sanitizeFilePart(author) + "__" + sanitizeFilePart(id)

	// Optional fields are used only when they are present and contain allowed URLs.
	var thumbLink, thumbName string
	if cover := strings.TrimSpace(item.Video.OriginCover); cover != "" {
		if _, err := tv.service.parseAllowedURL(cover, true); err == nil {
			thumbLink = cover
			thumbName = name + ".jpg"
		}
	}

	var soundLink, soundName, performer, title string
	var soundDuration float64
	if m := item.Music; m != nil {
		if playURL := strings.TrimSpace(m.PlayURL); playURL != "" {
			if _, err := tv.service.parseAllowedURL(playURL, true); err == nil {
				soundLink = playURL
				soundName = name + ".mp3"
				performer = m.AuthorName
				title = m.Title
				soundDuration = m.Duration
			}
		}
	}

	tv.videoName = name + ".mp4"
	tv.videoID = id
	tv.videoLink = playAddr
	tv.thumbLink = thumbLink
	tv.thumbName = thumbName
	tv.soundLink = soundLink
	tv.soundName = soundName
	tv.performer = performer
	tv.title = title
	tv.soundDur = soundDuration
	tv.width = item.Video.Width
	tv.height = item.Video.Height
	tv.duration = item.Video.Duration
	return nil
}

func sanitizeFilePart(value string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	result := strings.Trim(b.String(), "_-")
	if result == "" {
		return "unknown"
	}
	if len(result) > 64 {
		result = result[:64]
	}
	return result
}

func (tv *TiktokVideo) GetVideoLink() string {
	return tv.videoLink
}

func (tv *TiktokVideo) GetVideoID() string {
	return tv.videoID
}

func (tv *TiktokVideo) DownloadAll() error {
	if tv.videoLink == "" || tv.videoName == "" {
		return errors.New("tiktok: video is not resolved")
	}
	if tv.downloadDir != "" {
		_ = tv.Cleanup()
	}

	dir, err := os.MkdirTemp("", "download_bot-*")
	if err != nil {
		return fmt.Errorf("tiktok: create temporary directory: %w", err)
	}
	tv.downloadDir = dir
	tv.videoPath = filepath.Join(dir, tv.videoName)
	tv.thumbPath = ""
	tv.soundPath = ""

	var (
		wg                 sync.WaitGroup
		videoErr           error
		thumbErr, soundErr error
		hasThumb, hasSound bool
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		videoErr = tv.downloadAsset(tv.videoLink, tv.videoPath, MediaVideo)
	}()
	if tv.thumbLink != "" && tv.thumbName != "" {
		hasThumb = true
		tv.thumbPath = filepath.Join(dir, tv.thumbName)
		wg.Add(1)
		go func() {
			defer wg.Done()
			thumbErr = tv.downloadAsset(tv.thumbLink, tv.thumbPath, MediaImage)
		}()
	}
	if tv.soundLink != "" && tv.soundName != "" {
		hasSound = true
		tv.soundPath = filepath.Join(dir, tv.soundName)
		wg.Add(1)
		go func() {
			defer wg.Done()
			soundErr = tv.downloadAsset(tv.soundLink, tv.soundPath, MediaAudio)
		}()
	}
	wg.Wait()

	if videoErr != nil {
		_ = tv.Cleanup()
		return fmt.Errorf("tiktok: download video: %w", videoErr)
	}
	log.Printf("Видео загружено: %s", tv.videoName)

	if hasThumb && thumbErr != nil {
		log.Printf("Превью не загружено, видео будет отправлено без него: %v", thumbErr)
		tv.thumbPath = ""
	}
	if hasSound && soundErr != nil {
		log.Printf("Звук не загружен, будет отправлено только видео: %v", soundErr)
		tv.soundPath = ""
	}
	return nil
}

func (tv *TiktokVideo) downloadAsset(link, dst string, kind MediaKind) error {
	ctx, cancel := context.WithTimeout(context.Background(), assetTimeout)
	defer cancel()
	return tv.service.Download(ctx, link, dst, kind)
}

// Cleanup removes the per-request temporary directory with all downloaded files.
func (tv *TiktokVideo) Cleanup() error {
	if tv.downloadDir == "" {
		return nil
	}
	err := os.RemoveAll(tv.downloadDir)
	tv.downloadDir = ""
	tv.videoPath = ""
	tv.thumbPath = ""
	tv.soundPath = ""
	return err
}

func (tv *TiktokVideo) GetDuration() float64 {
	return tv.duration
}

func (tv *TiktokVideo) GetSoundDuration() float64 {
	return tv.soundDur
}

func (tv *TiktokVideo) GetSoundPerformer() string {
	return tv.performer
}

func (tv *TiktokVideo) GetSoundTitle() string {
	return tv.title
}

func (tv *TiktokVideo) GetSoundName() string {
	return tv.soundName
}

func (tv *TiktokVideo) GetWidth() float64 {
	return tv.width
}

func (tv *TiktokVideo) GetHeight() float64 {
	return tv.height
}

func (tv *TiktokVideo) GetVideoName() string {
	return tv.videoName
}

func (tv *TiktokVideo) GetVideoPath() string {
	return tv.videoPath
}

func (tv *TiktokVideo) GetThumbnailPath() string {
	return tv.thumbPath
}

func (tv *TiktokVideo) GetSoundPath() string {
	return tv.soundPath
}
