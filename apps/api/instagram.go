package main

// 인스타그램 게시. 홍보 이미지는 브라우저 캔버스가 그리기 때문에 관리자가 올린 JPEG를 받아 게시한다.
// Graph API는 파일을 받지 않고 공개 URL에서 이미지를 가져가므로, 게시가 끝날 때까지만
// 메모리에 두고 /instagram/media/로 내준다.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	igGraphBase = "https://graph.facebook.com/v27.0"
	// nginx가 /api를 떼고 넘겨서 서버는 자기 경로 앞에 무엇이 붙는지 모른다(apps/web/nginx.conf).
	igMediaPublicPath = "/api/instagram/media/"

	igMaxImages     = 10
	igMaxImageBytes = 8 << 20
	// 호스트 nginx의 client_max_body_size와 같다(deploy/nginx/hiphouse.kr.conf).
	igMaxBodyBytes = 20 << 20
	igCaptionMax   = 2200
	igMaxTags      = 20
	// 인스타그램 피드가 받는 가로세로 비율 범위.
	igMinRatio = 0.8
	igMaxRatio = 1.91

	igMediaTTL    = 15 * time.Minute
	igPollEvery   = 2 * time.Second
	igPollTimeout = 90 * time.Second
	igPublishTime = 4 * time.Minute
)

var igUsernameRe = regexp.MustCompile(`^[a-z0-9._]{1,30}$`)

// normalizeInstagramUsername은 "@name"이나 프로필 주소를 붙여 넣어도 사용자 이름만 남긴다.
// 빈 값은 "지움"이라는 뜻으로 그대로 돌려준다.
func normalizeInstagramUsername(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.Index(s, "instagram.com/"); i >= 0 {
		s = s[i+len("instagram.com/"):]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimPrefix(s, "@")
	if s == "" {
		return "", nil
	}
	if !igUsernameRe.MatchString(s) {
		return "", errors.New("인스타그램 아이디는 영문 소문자, 숫자, 마침표, 밑줄로 30자까지 쓸 수 있습니다")
	}
	return s, nil
}

type igMediaStore struct {
	mu sync.Mutex
	m  map[string]igMedia
}

type igMedia struct {
	data    []byte
	expires time.Time
}

func newIGMediaStore() *igMediaStore {
	return &igMediaStore{m: map[string]igMedia{}}
}

// put은 추측할 수 없는 이름으로 이미지를 맡는다. 게시가 중간에 죽어 drop이 안 불려도 TTL 뒤에 다음 put이 치운다.
func (s *igMediaStore) put(data []byte, now time.Time) string {
	b := make([]byte, 16)
	rand.Read(b)
	token := hex.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.m {
		if now.After(v.expires) {
			delete(s.m, k)
		}
	}
	s.m[token] = igMedia{data: data, expires: now.Add(igMediaTTL)}
	return token
}

func (s *igMediaStore) get(token string, now time.Time) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[token]
	if !ok || now.After(v.expires) {
		return nil, false
	}
	return v.data, true
}

func (s *igMediaStore) drop(tokens []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range tokens {
		delete(s.m, t)
	}
}

type instagramClient struct {
	base      string
	userID    string
	token     string
	http      *http.Client
	pollEvery time.Duration
}

// newInstagramClient는 .env에 계정 id와 토큰이 둘 다 있을 때만 클라이언트를 만든다. 없으면 nil이고 게시 기능이 꺼진다.
func newInstagramClient() *instagramClient {
	userID, token := os.Getenv("INSTAGRAM_USER_ID"), os.Getenv("INSTAGRAM_ACCESS_TOKEN")
	if userID == "" || token == "" {
		return nil
	}
	return &instagramClient{
		base:      igGraphBase,
		userID:    userID,
		token:     token,
		http:      &http.Client{Timeout: 60 * time.Second},
		pollEvery: igPollEvery,
	}
}

type igResponse struct {
	ID         string `json:"id"`
	StatusCode string `json:"status_code"`
	Status     string `json:"status"`
	Permalink  string `json:"permalink"`
	Error      *struct {
		Message   string `json:"message"`
		UserTitle string `json:"error_user_title"`
		UserMsg   string `json:"error_user_msg"`
	} `json:"error"`
}

// call은 토큰을 Authorization 헤더로 보낸다. 주소에 실으면 net/http 오류 문구에 주소가 통째로 들어가
// 토큰이 로그와 관리자 화면에 찍힌다.
func (c *instagramClient) call(ctx context.Context, method, path string, params url.Values) (igResponse, error) {
	var out igResponse
	target := c.base + path
	var body io.Reader
	if method == http.MethodGet {
		target += "?" + params.Encode()
	} else {
		body = strings.NewReader(params.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("인스타그램 서버에 연결하지 못했습니다: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("인스타그램 응답을 읽지 못했습니다 (HTTP %d)", res.StatusCode)
	}
	if e := out.Error; e != nil {
		// error_user_msg가 "어느 사용자를 태그할 수 없다"처럼 고칠 곳을 알려 준다. message는 내부 코드에 가깝다.
		msg := strings.TrimSpace(e.UserTitle + " " + e.UserMsg)
		if msg == "" {
			msg = e.Message
		}
		return out, errors.New("인스타그램 오류: " + msg)
	}
	return out, nil
}

// igUserTags는 사람 태그를 사진 가운데 높이에 가로로 고르게 놓는다. 좌표는 0~1 비율이다.
func igUserTags(usernames []string) string {
	type tag struct {
		Username string  `json:"username"`
		X        float64 `json:"x"`
		Y        float64 `json:"y"`
	}
	tags := make([]tag, len(usernames))
	for i, u := range usernames {
		tags[i] = tag{Username: u, X: float64(i+1) / float64(len(usernames)+1), Y: 0.5}
	}
	b, _ := json.Marshal(tags)
	return string(b)
}

func (c *instagramClient) createImage(ctx context.Context, imageURL, caption string, tags []string, carouselItem bool) (string, error) {
	p := url.Values{"image_url": {imageURL}}
	if carouselItem {
		p.Set("is_carousel_item", "true")
	} else if caption != "" {
		p.Set("caption", caption)
	}
	if len(tags) > 0 {
		p.Set("user_tags", igUserTags(tags))
	}
	res, err := c.call(ctx, http.MethodPost, "/"+c.userID+"/media", p)
	return res.ID, err
}

// waitFinished는 컨테이너 처리가 끝나길 기다린다. 캐러셀은 만든 직후 IN_PROGRESS라서 바로 게시하면 실패한다.
func (c *instagramClient) waitFinished(ctx context.Context, containerID string) error {
	deadline := time.Now().Add(igPollTimeout)
	for {
		res, err := c.call(ctx, http.MethodGet, "/"+containerID, url.Values{"fields": {"status_code,status"}})
		if err != nil {
			return err
		}
		switch res.StatusCode {
		case "FINISHED", "PUBLISHED":
			return nil
		case "ERROR", "EXPIRED":
			return errors.New("인스타그램이 이미지를 처리하지 못했습니다: " + res.Status)
		}
		if time.Now().After(deadline) {
			return errors.New("인스타그램이 이미지를 처리하는 데 너무 오래 걸립니다")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.pollEvery):
		}
	}
}

// publish는 이미지가 한 장이면 단일 게시물, 여러 장이면 캐러셀로 올린다. 사람 태그는 첫 장에만 붙인다.
// permalink는 게시가 끝난 뒤에 따로 조회하므로, 조회만 실패하면 빈 값으로 두고 게시는 성공으로 본다.
func (c *instagramClient) publish(ctx context.Context, imageURLs []string, caption string, tags []string) (mediaID, permalink string, err error) {
	if len(imageURLs) == 0 {
		return "", "", errors.New("이미지가 없습니다")
	}
	var container string
	if len(imageURLs) == 1 {
		container, err = c.createImage(ctx, imageURLs[0], caption, tags, false)
	} else {
		children := make([]string, len(imageURLs))
		for i, u := range imageURLs {
			var t []string
			if i == 0 {
				t = tags
			}
			if children[i], err = c.createImage(ctx, u, "", t, true); err != nil {
				return "", "", err
			}
		}
		var res igResponse
		res, err = c.call(ctx, http.MethodPost, "/"+c.userID+"/media", url.Values{
			"media_type": {"CAROUSEL"},
			"children":   {strings.Join(children, ",")},
			"caption":    {caption},
		})
		container = res.ID
	}
	if err != nil {
		return "", "", err
	}
	if err := c.waitFinished(ctx, container); err != nil {
		return "", "", err
	}
	res, err := c.call(ctx, http.MethodPost, "/"+c.userID+"/media_publish", url.Values{"creation_id": {container}})
	if err != nil {
		return "", "", err
	}
	mediaID = res.ID
	if link, err := c.call(ctx, http.MethodGet, "/"+mediaID, url.Values{"fields": {"permalink"}}); err != nil {
		log.Printf("instagram: 게시는 됐지만 permalink 조회 실패 (%s): %v", mediaID, err)
	} else {
		permalink = link.Permalink
	}
	return mediaID, permalink, nil
}

type InstagramPost struct {
	ID        int64  `json:"id" db:"id"`
	AlbumID   string `json:"album_id" db:"album_id"`
	Kind      string `json:"kind" db:"kind"`
	MediaID   string `json:"media_id" db:"media_id"`
	Permalink string `json:"permalink" db:"permalink"`
	CreatedAt string `json:"created_at" db:"created_at"`
}

// created_at은 브라우저 Date가 그대로 읽도록 ISO 8601(UTC)로 준다. ::text 형식은 Safari가 못 읽는다.
const instagramPostCols = `id, album_id, kind, media_id, permalink,
	to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') AS created_at`

// validateInstagramImage는 인스타그램이 받는 형식인지 본다. 픽셀 전체를 디코딩하지 않는다.
func validateInstagramImage(data []byte) error {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "jpeg" {
		return errors.New("JPEG 이미지만 게시할 수 있습니다")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return errors.New("이미지 크기를 읽지 못했습니다")
	}
	if ratio := float64(cfg.Width) / float64(cfg.Height); ratio < igMinRatio || ratio > igMaxRatio {
		return errors.New("이미지 비율은 4:5에서 1.91:1 사이여야 합니다")
	}
	return nil
}

// adminListInstagramPosts는 최근 게시 기록과 게시 기능이 켜져 있는지를 준다.
func (s *server) adminListInstagramPosts(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(), "SELECT "+instagramPostCols+" FROM instagram_posts ORDER BY id DESC LIMIT 500")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	posts, err := pgx.CollectRows(rows, pgx.RowToStructByName[InstagramPost])
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"configured": s.ig != nil, "posts": posts})
}

// adminPublishInstagram은 multipart로 album_id, kind(new|anniversary), caption, tag 여러 개, image 여러 개를 받는다.
// image는 보낸 순서대로 올라간다. 실제 계정에 바로 올라가고, 되돌리려면 인스타그램 앱에서 지워야 한다.
func (s *server) adminPublishInstagram(w http.ResponseWriter, r *http.Request) {
	if s.ig == nil {
		writeErr(w, 503, "인스타그램 게시가 설정되지 않았습니다. INSTAGRAM_USER_ID와 INSTAGRAM_ACCESS_TOKEN을 넣어 주세요")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, igMaxBodyBytes)
	if err := r.ParseMultipartForm(igMaxBodyBytes); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, 413, fmt.Sprintf("이미지를 합쳐 %dMB 이하로 올려 주세요", igMaxBodyBytes>>20))
			return
		}
		writeErr(w, 400, "multipart 본문을 읽지 못했습니다: "+err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()

	albumID, kind := r.FormValue("album_id"), r.FormValue("kind")
	caption := strings.TrimSpace(r.FormValue("caption"))
	if kind != "new" && kind != "anniversary" {
		writeErr(w, 400, "kind는 new 또는 anniversary여야 합니다")
		return
	}
	if len([]rune(caption)) > igCaptionMax {
		writeErr(w, 400, fmt.Sprintf("문구는 %d자까지 쓸 수 있습니다", igCaptionMax))
		return
	}
	var tags []string
	for _, raw := range r.MultipartForm.Value["tag"] {
		u, err := normalizeInstagramUsername(raw)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if u != "" {
			tags = append(tags, u)
		}
	}
	if len(tags) > igMaxTags {
		writeErr(w, 400, fmt.Sprintf("사람 태그는 %d명까지 붙일 수 있습니다", igMaxTags))
		return
	}

	files := r.MultipartForm.File["image"]
	if len(files) == 0 || len(files) > igMaxImages {
		writeErr(w, 400, fmt.Sprintf("이미지는 1장에서 %d장까지 올릴 수 있습니다", igMaxImages))
		return
	}
	images := make([][]byte, len(files))
	for i, fh := range files {
		if fh.Size > igMaxImageBytes {
			writeErr(w, 413, fmt.Sprintf("이미지 한 장은 %dMB 이하여야 합니다", igMaxImageBytes>>20))
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := validateInstagramImage(data); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		images[i] = data
	}

	var exists bool
	if err := s.db.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM albums WHERE id=$1 AND deleted_at IS NULL)", albumID).Scan(&exists); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !exists {
		writeErr(w, 404, "album not found")
		return
	}

	// 게시 버튼을 두 번 누르거나 응답이 늦어 다시 누르면 같은 글이 두 번 올라간다.
	if !s.igBusy.TryLock() {
		writeErr(w, 409, "다른 게시가 진행 중입니다. 잠시 뒤에 게시 기록을 확인해 주세요")
		return
	}
	defer s.igBusy.Unlock()

	origin := siteOrigin(r)
	if u, err := url.Parse(origin); err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		writeErr(w, 400, "로컬 서버에서는 게시할 수 없습니다. 인스타그램이 이미지를 가져갈 공개 주소가 필요합니다")
		return
	}
	tokens := make([]string, len(images))
	urls := make([]string, len(images))
	for i, data := range images {
		tokens[i] = s.igMedia.put(data, time.Now())
		urls[i] = origin + igMediaPublicPath + tokens[i] + ".jpg"
	}
	defer s.igMedia.drop(tokens)

	// 프록시 타임아웃으로 요청이 끊겨도 게시와 기록은 끝까지 간다. 중간에 멈추면 글은 올라갔는데 기록이 없어 다시 올리게 된다.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), igPublishTime)
	defer cancel()
	mediaID, permalink, err := s.ig.publish(ctx, urls, caption, tags)
	if err != nil {
		log.Printf("instagram: 게시 실패 album=%s kind=%s: %v", albumID, kind, err)
		writeErr(w, 502, err.Error())
		return
	}
	rows, err := s.db.Query(ctx,
		"INSERT INTO instagram_posts(album_id, kind, media_id, permalink, caption) VALUES($1,$2,$3,$4,$5) RETURNING "+instagramPostCols,
		albumID, kind, mediaID, permalink, caption)
	if err != nil {
		log.Printf("instagram: 게시는 됐지만 기록 실패 album=%s media=%s: %v", albumID, mediaID, err)
		writeErr(w, 500, "게시는 됐지만 기록을 남기지 못했습니다: "+err.Error())
		return
	}
	post, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[InstagramPost])
	if err != nil {
		log.Printf("instagram: 게시는 됐지만 기록 실패 album=%s media=%s: %v", albumID, mediaID, err)
		writeErr(w, 500, "게시는 됐지만 기록을 남기지 못했습니다: "+err.Error())
		return
	}
	log.Printf("instagram: 게시 album=%s kind=%s media=%s", albumID, kind, mediaID)
	writeJSON(w, 201, post)
}

// getInstagramMedia는 게시 중인 이미지를 인스타그램 서버가 가져가는 주소다. 이름을 모르면 받을 수 없다.
func (s *server) getInstagramMedia(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutSuffix(r.PathValue("name"), ".jpg")
	data, found := s.igMedia.get(token, time.Now())
	if !ok || !found {
		writeErr(w, 404, "not found")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// updateArtistInstagram은 사람 태그와 문구 멘션에 쓰는 인스타그램 아이디만 바꾼다. 빈 값이면 지운다.
func (s *server) updateArtistInstagram(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
	}
	if !decode(w, r, &body) {
		return
	}
	username, err := normalizeInstagramUsername(body.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	tag, err := s.db.Exec(r.Context(), "UPDATE artists SET instagram_username=NULLIF($2,'') WHERE id=$1", r.PathValue("id"), username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		writeErr(w, 404, "artist not found")
		return
	}
	writeJSON(w, 200, map[string]any{"instagram_username": nilIfBlank(&username)})
}
