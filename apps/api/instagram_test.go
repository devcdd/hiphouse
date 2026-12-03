package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNormalizeInstagramUsername(t *testing.T) {
	ok := map[string]string{
		"":                                       "",
		"  ":                                     "",
		"@HipHouse.kr":                           "hiphouse.kr",
		"hip_house":                              "hip_house",
		"https://www.instagram.com/hiphouse.kr/": "hiphouse.kr",
		"instagram.com/hiphouse.kr?igsh=abc":     "hiphouse.kr",
	}
	for in, want := range ok {
		got, err := normalizeInstagramUsername(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"박재범", "has space", "a-b", strings.Repeat("a", 31)} {
		if got, err := normalizeInstagramUsername(in); err == nil {
			t.Errorf("%q: 거절해야 하는데 %q로 통과", in, got)
		}
	}
}

func TestIGUserTags(t *testing.T) {
	var got []struct {
		Username string
		X, Y     float64
	}
	if err := json.Unmarshal([]byte(igUserTags([]string{"a", "b", "c"})), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Username != "a" || got[0].X != 0.25 || got[1].X != 0.5 || got[2].X != 0.75 || got[1].Y != 0.5 {
		t.Fatalf("태그 좌표가 고르게 놓이지 않음: %+v", got)
	}
}

func TestIGMediaStore(t *testing.T) {
	s := newIGMediaStore()
	now := time.Now()
	a := s.put([]byte("a"), now)
	if got, ok := s.get(a, now); !ok || string(got) != "a" {
		t.Fatal("넣은 이미지를 못 읽음")
	}
	if _, ok := s.get(a, now.Add(igMediaTTL+time.Second)); ok {
		t.Fatal("TTL이 지난 이미지를 내줌")
	}
	// 지난 항목은 다음 put이 치운다.
	b := s.put([]byte("b"), now.Add(igMediaTTL+time.Second))
	if len(s.m) != 1 {
		t.Fatalf("만료된 항목이 남음: %d개", len(s.m))
	}
	s.drop([]string{b})
	if _, ok := s.get(b, now.Add(igMediaTTL+time.Second)); ok {
		t.Fatal("drop한 이미지를 내줌")
	}
}

func TestValidateInstagramImage(t *testing.T) {
	enc := func(w, h int, asPNG bool) []byte {
		var buf bytes.Buffer
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		if asPNG {
			png.Encode(&buf, img)
		} else {
			jpeg.Encode(&buf, img, nil)
		}
		return buf.Bytes()
	}
	if err := validateInstagramImage(enc(1080, 1350, false)); err != nil {
		t.Errorf("4:5 JPEG는 통과해야 함: %v", err)
	}
	if err := validateInstagramImage(enc(1080, 1350, true)); err == nil {
		t.Error("PNG는 거절해야 함")
	}
	if err := validateInstagramImage(enc(1080, 1920, false)); err == nil {
		t.Error("9:16은 피드 비율을 벗어나서 거절해야 함")
	}
}

// fakeGraph는 Graph API가 받은 요청을 순서대로 적고, 캐러셀 컨테이너는 한 번 IN_PROGRESS를 준 뒤 FINISHED를 준다.
type fakeGraph struct {
	mu    sync.Mutex
	calls []string
	forms []map[string]string
	polls int
	fail  string
}

func (f *fakeGraph) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("토큰은 헤더로 가야 함: %q", r.Header.Get("Authorization"))
		}
		if strings.Contains(r.URL.RawQuery, "tok") {
			t.Errorf("토큰이 주소에 실림: %s", r.URL.RawQuery)
		}
		r.ParseForm()
		form := map[string]string{}
		for k := range r.PostForm {
			form[k] = r.PostForm.Get(k)
		}
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.forms = append(f.forms, form)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/u1/media":
			if f.fail != "" && form["user_tags"] != "" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":{"message":"Invalid user id","error_user_title":"Cannot load user","error_user_msg":"` + f.fail + `"}}`))
				return
			}
			if form["media_type"] == "CAROUSEL" {
				w.Write([]byte(`{"id":"carousel"}`))
				return
			}
			w.Write([]byte(`{"id":"c` + string(rune('0'+len(f.calls))) + `"}`))
		case r.Method == http.MethodGet && r.URL.Query().Get("fields") == "status_code,status":
			f.polls++
			if f.polls == 1 {
				w.Write([]byte(`{"status_code":"IN_PROGRESS"}`))
				return
			}
			w.Write([]byte(`{"status_code":"FINISHED"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/u1/media_publish":
			w.Write([]byte(`{"id":"m1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/m1":
			w.Write([]byte(`{"permalink":"https://www.instagram.com/p/abc/"}`))
		default:
			t.Errorf("예상 못 한 요청: %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}
}

func newFakeClient(t *testing.T, f *fakeGraph) *instagramClient {
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	return &instagramClient{base: srv.URL, userID: "u1", token: "tok", http: srv.Client(), pollEvery: time.Millisecond}
}

func TestInstagramPublishCarousel(t *testing.T) {
	f := &fakeGraph{}
	c := newFakeClient(t, f)
	mediaID, permalink, err := c.publish(context.Background(), []string{"https://x/1.jpg", "https://x/2.jpg"}, "문구 @a", []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if mediaID != "m1" || permalink != "https://www.instagram.com/p/abc/" {
		t.Fatalf("결과가 다름: %q %q", mediaID, permalink)
	}
	want := []string{"POST /u1/media", "POST /u1/media", "POST /u1/media", "GET /carousel", "GET /carousel", "POST /u1/media_publish", "GET /m1"}
	if strings.Join(f.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("호출 순서가 다름:\n got %v\nwant %v", f.calls, want)
	}
	first, second, carousel := f.forms[0], f.forms[1], f.forms[2]
	if first["is_carousel_item"] != "true" || first["user_tags"] == "" || first["caption"] != "" {
		t.Errorf("첫 장은 캐러셀 항목이고 태그만 붙어야 함: %v", first)
	}
	if second["user_tags"] != "" {
		t.Errorf("둘째 장에는 태그를 붙이지 않음: %v", second)
	}
	if carousel["children"] != "c1,c2" || carousel["caption"] != "문구 @a" {
		t.Errorf("캐러셀 컨테이너가 다름: %v", carousel)
	}
	if f.forms[5]["creation_id"] != "carousel" {
		t.Errorf("게시 대상이 다름: %v", f.forms[5])
	}
}

func TestInstagramPublishSingle(t *testing.T) {
	f := &fakeGraph{polls: 1}
	c := newFakeClient(t, f)
	if _, _, err := c.publish(context.Background(), []string{"https://x/1.jpg"}, "문구", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.forms[0]; got["caption"] != "문구" || got["is_carousel_item"] != "" || got["user_tags"] != "" {
		t.Errorf("한 장이면 문구를 이미지 컨테이너에 싣는다: %v", got)
	}
	if f.forms[2]["creation_id"] != "c1" {
		t.Errorf("게시 대상이 다름: %v", f.forms[2])
	}
}

func TestInstagramPublishSurfacesUserMessage(t *testing.T) {
	f := &fakeGraph{fail: "The following user(s) cannot be accessed: nobody"}
	c := newFakeClient(t, f)
	_, _, err := c.publish(context.Background(), []string{"https://x/1.jpg", "https://x/2.jpg"}, "문구", []string{"nobody"})
	if err == nil || !strings.Contains(err.Error(), "cannot be accessed: nobody") {
		t.Fatalf("태그 실패 사유가 그대로 보여야 함: %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("첫 컨테이너가 실패하면 멈춰야 함: %v", f.calls)
	}
	if strings.Contains(err.Error(), "tok") {
		t.Fatalf("오류 문구에 토큰이 들어감: %v", err)
	}
}
