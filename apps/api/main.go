package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type server struct {
	db          *pgxpool.Pool
	jwtSecret   []byte
	kakaoKey    string
	kakaoSecret string
	adminIDs    map[string]bool
	sp          *spotifyTokens
	apple       *appleAuth
	codeLimiter *windowLimiter
	// 이메일 로그인 실패 횟수. 이메일 기준과 IP 기준을 따로 센다.
	loginEmailFails *windowLimiter
	loginIPFails    *windowLimiter
	// 인스타그램 게시(instagram.go). ig는 설정이 없으면 nil이다.
	ig      *instagramClient
	igMedia *igMediaStore
	igBusy  sync.Mutex
}

func main() {
	// Single source of truth: repo-root .env (dev cwd is apps/api). Real env wins.
	loadDotenv(env("ENV_FILE", ""), "../../.env", ".env")

	dsn := env("DATABASE_URL", "postgres://hiphouse:hiphouse@localhost:5432/hiphouse")
	port := env("PORT", "8080")

	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		log.Fatalf("db config: %v", err)
	}
	// JIT off. 앨범 검색은 트랙·아티스트를 EXISTS로 훑어서 추정 비용이 11만을 넘고,
	// 그러면 Postgres 기본값(jit_above_cost=100000)이 매 요청마다 LLVM 컴파일을 돌린다.
	// 실측(앨범 3.4k / 트랙 13.7k): JIT on 314ms, off 8ms — 컴파일 비용이 쿼리 자체보다
	// 40배 크다. 테이블이 작고 쿼리가 짧은 이 워크로드엔 JIT가 이득을 낼 구간이 없다.
	cfg.ConnConfig.RuntimeParams["jit"] = "off"
	// 오타 대비 검색의 <% 연산자는 문턱값을 이 설정에서 읽는다. 연산자를 써야 트라이그램 인덱스를 탄다.
	cfg.ConnConfig.RuntimeParams["pg_trgm.word_similarity_threshold"] = searchFuzzyThreshold
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatalf("db pool: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		log.Fatalf("db ping (is `docker compose up -d db` running?): %v", err)
	}

	s := &server{
		db:              pool,
		jwtSecret:       []byte(env("JWT_SECRET", "dev-insecure-secret-change-me")),
		kakaoKey:        os.Getenv("KAKAO_REST_API_KEY"),
		kakaoSecret:     os.Getenv("KAKAO_CLIENT_SECRET"),
		adminIDs:        parseAdminIDs(os.Getenv("ADMIN_KAKAO_IDS")),
		sp:              newSpotifyTokens(),
		apple:           &appleAuth{},
		codeLimiter:     newWindowLimiter(emailCodeIPLimit, emailCodeIPWindow),
		loginEmailFails: newWindowLimiter(loginFailEmailLimit, loginFailWindow),
		loginIPFails:    newWindowLimiter(loginFailIPLimit, loginFailWindow),
		ig:              newInstagramClient(),
		igMedia:         newIGMediaStore(),
	}
	if err := s.ensureAuthSchema(ctx); err != nil {
		log.Fatalf("auth schema: %v", err)
	}
	if err := s.ensureSearchSchema(ctx); err != nil {
		log.Fatalf("search schema: %v", err)
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	// Auth
	mux.HandleFunc("POST /auth/kakao", s.loginKakao)
	mux.HandleFunc("POST /auth/email/code", s.requestEmailCode)
	mux.HandleFunc("POST /auth/email/signup", s.signupEmail)
	mux.HandleFunc("POST /auth/email/login", s.loginEmail)
	mux.HandleFunc("POST /auth/email/reset", s.resetPassword)
	mux.HandleFunc("POST /auth/refresh", s.refreshSession)
	mux.HandleFunc("POST /auth/logout", s.logout)
	mux.HandleFunc("GET /me", s.requireAuth(s.me))
	mux.HandleFunc("PUT /me", s.requireAuth(s.updateMe))
	mux.HandleFunc("DELETE /me", s.requireAuth(s.requestWithdraw))
	mux.HandleFunc("POST /me/withdraw/cancel", s.requireAuth(s.cancelWithdraw))
	mux.HandleFunc("PUT /me/avatar", s.requireAuth(s.putAvatar))
	mux.HandleFunc("DELETE /me/avatar", s.requireAuth(s.deleteAvatar))
	mux.HandleFunc("GET /me/wall", s.requireAuth(s.listMyWallPosts))
	mux.HandleFunc("GET /me/artist-claim", s.requireAuth(s.getMyClaim))
	mux.HandleFunc("PUT /me/artist-claim", s.requireAuth(s.putMyClaim))
	mux.HandleFunc("DELETE /me/artist-claim", s.requireAuth(s.deleteMyClaim))

	// 공개 프로필 — 닉네임/평가 통계와 평가한 앨범. 로그인 없이 열람 가능.
	mux.HandleFunc("GET /users/{id}", s.getPublicUser)
	mux.HandleFunc("GET /users/{id}/ratings", s.listPublicRatedAlbums)
	mux.HandleFunc("GET /users/{id}/avatar", s.getAvatar)

	// 링크 스크래퍼용 메타 프리렌더 (nginx가 봇 UA만 여기로 넘긴다)
	mux.HandleFunc("GET /og/albums/{id}", s.ogAlbum)
	mux.HandleFunc("GET /og/artists/{id}", s.ogArtist)
	mux.HandleFunc("GET /sitemap.xml", s.sitemap)

	// Favorites (auth required)
	mux.HandleFunc("GET /favorites", s.requireAuth(s.listFavorites))
	mux.HandleFunc("POST /favorites", s.requireAuth(s.addFavorite))
	mux.HandleFunc("DELETE /favorites/{albumId}", s.requireAuth(s.removeFavorite))

	// Artist follows (auth required)
	mux.HandleFunc("GET /follows", s.requireAuth(s.listFollows))
	mux.HandleFunc("POST /follows", s.requireAuth(s.addFollow))
	mux.HandleFunc("DELETE /follows/{artistId}", s.requireAuth(s.removeFollow))

	// Ratings (auth required) — the caller's own scores, half-star granularity
	mux.HandleFunc("GET /ratings", s.requireAuth(s.listRatings))
	mux.HandleFunc("GET /ratings/albums", s.requireAuth(s.listRatedAlbums))
	mux.HandleFunc("PUT /ratings/{albumId}", s.requireAuth(s.putRating))
	mux.HandleFunc("DELETE /ratings/{albumId}", s.requireAuth(s.deleteRating))

	// "힙합이 아니에요" 신고 / "앨범명 좀 바꿔주세요" 요청 — 둘 다 사용자당 앨범 1건 (auth required)
	mux.HandleFunc("GET /not-hiphop", s.requireAuth(s.listFlags(tblNotHiphop)))
	mux.HandleFunc("POST /albums/{id}/not-hiphop", s.requireAuth(s.addFlag(tblNotHiphop)))
	mux.HandleFunc("DELETE /albums/{id}/not-hiphop", s.requireAuth(s.removeFlag(tblNotHiphop)))
	mux.HandleFunc("GET /rename-requests", s.requireAuth(s.listFlags(tblRename)))
	mux.HandleFunc("POST /albums/{id}/rename-request", s.requireAuth(s.addFlag(tblRename)))
	mux.HandleFunc("DELETE /albums/{id}/rename-request", s.requireAuth(s.removeFlag(tblRename)))

	// Comments — reads public, writing/deleting requires auth
	mux.HandleFunc("GET /albums/{id}/comments", s.listComments)
	mux.HandleFunc("GET /comments/{id}/replies", s.listReplies)
	mux.HandleFunc("POST /albums/{id}/comments", s.requireAuth(s.addComment))
	mux.HandleFunc("PUT /comments/{id}", s.requireAuth(s.updateComment))
	mux.HandleFunc("DELETE /comments/{id}", s.requireAuth(s.deleteComment))

	// Albums — reads public, writes admin-only
	mux.HandleFunc("GET /albums", s.listAlbums)
	mux.HandleFunc("GET /albums/years", s.listYears)
	mux.HandleFunc("GET /albums/on-this-day", s.listOnThisDay)
	mux.HandleFunc("POST /albums", s.requireAdmin(s.createAlbum))
	mux.HandleFunc("GET /albums/{id}", s.getAlbum)
	// 일반 사용자에겐 Spotify 임베드만 노출한다 — 우리 DB 트랙 목록은 관리자 편집용.
	mux.HandleFunc("GET /albums/{id}/tracks", s.requireAdmin(s.listAlbumTracks))
	mux.HandleFunc("PUT /albums/{id}/tracks/{trackId}/display-name", s.requireAdmin(s.updateTrackDisplayName))
	mux.HandleFunc("GET /albums/{id}/featured-artists", s.requireAdmin(s.listAlbumFeaturedArtists))
	mux.HandleFunc("PUT /albums/{id}", s.requireAdmin(s.updateAlbum))
	mux.HandleFunc("PUT /albums/{id}/display-name", s.requireAdmin(s.updateAlbumDisplayName))
	mux.HandleFunc("PUT /albums/{id}/info", s.requireAdmin(s.updateAlbumInfo))
	mux.HandleFunc("PUT /albums/{id}/artists", s.requireAdmin(s.updateAlbumArtists))
	mux.HandleFunc("GET /albums/{id}/awards", s.listAwards("album_id"))
	mux.HandleFunc("POST /albums/{id}/awards", s.requireAdmin(s.addAward("album_id")))
	mux.HandleFunc("DELETE /albums/{id}", s.requireAdmin(s.deleteAlbum))
	mux.HandleFunc("GET /admin/album-tombstones", s.requireAdmin(s.listAlbumTombstones))
	mux.HandleFunc("DELETE /admin/album-tombstones/{id}", s.requireAdmin(s.deleteAlbumTombstone))

	// Artists — reads public, writes admin-only
	mux.HandleFunc("GET /artists", s.listArtists)
	mux.HandleFunc("POST /artists", s.requireAdmin(s.createArtist))
	mux.HandleFunc("GET /artists/{id}", s.getArtist)
	mux.HandleFunc("PUT /artists/{id}", s.requireAdmin(s.updateArtist))
	mux.HandleFunc("PUT /artists/{id}/aliases", s.requireAdmin(s.updateArtistAliases))
	mux.HandleFunc("PUT /artists/{id}/display-name", s.requireAdmin(s.updateArtistDisplayName))
	mux.HandleFunc("PUT /artists/{id}/releases-watch", s.requireAdmin(s.updateArtistReleasesWatch))
	mux.HandleFunc("PUT /artists/{id}/instagram", s.requireAdmin(s.updateArtistInstagram))
	mux.HandleFunc("GET /artists/{id}/awards", s.listAwards("artist_id"))
	mux.HandleFunc("POST /artists/{id}/awards", s.requireAdmin(s.addAward("artist_id")))
	mux.HandleFunc("DELETE /awards/{id}", s.requireAdmin(s.deleteAward))
	mux.HandleFunc("GET /artists/{id}/wall", s.listWallPosts)
	mux.HandleFunc("POST /artists/{id}/wall", s.requireAuth(s.addWallPost))
	mux.HandleFunc("GET /artists/{id}/wall/quota", s.requireAuth(s.getWallQuota))
	mux.HandleFunc("GET /artists/{id}/wall/count", s.countWallPosts)
	mux.HandleFunc("DELETE /wall/{id}", s.requireAuth(s.deleteWallPost))
	mux.HandleFunc("POST /artists/merge", s.requireAdmin(s.mergeArtists))
	mux.HandleFunc("DELETE /artists/{id}", s.requireAdmin(s.deleteArtist))

	mux.HandleFunc("GET /admin/stats", s.requireAdmin(s.adminStats))
	mux.HandleFunc("GET /admin/users", s.requireAdmin(s.adminListUsers))
	mux.HandleFunc("DELETE /admin/users/{id}", s.requireAdmin(s.adminPurgeUser))
	mux.HandleFunc("GET /admin/artist-claims", s.requireAdmin(s.adminListClaims))
	mux.HandleFunc("PUT /admin/artist-claims/{userId}", s.requireAdmin(s.adminReviewClaim))
	mux.HandleFunc("GET /admin/not-hiphop", s.requireAdmin(s.adminListFlagged(tblNotHiphop)))
	mux.HandleFunc("DELETE /admin/not-hiphop/{id}", s.requireAdmin(s.adminClearFlags(tblNotHiphop)))
	mux.HandleFunc("GET /admin/rename-requests", s.requireAdmin(s.adminListFlagged(tblRename)))
	mux.HandleFunc("DELETE /admin/rename-requests/{id}", s.requireAdmin(s.adminClearFlags(tblRename)))

	// 인스타그램 게시. media는 인스타그램 서버가 이미지를 가져가는 주소라 로그인 없이 연다.
	mux.HandleFunc("GET /admin/instagram/posts", s.requireAdmin(s.adminListInstagramPosts))
	mux.HandleFunc("POST /admin/instagram/posts", s.requireAdmin(s.adminPublishInstagram))
	mux.HandleFunc("GET /instagram/media/{name}", s.getInstagramMedia)

	// Admin crawling — Spotify search + pull a picked artist's albums (or a single
	// picked album) into the DB
	mux.HandleFunc("GET /admin/spotify/keys", s.requireAdmin(s.adminSpotifyKeys))
	mux.HandleFunc("GET /admin/spotify/artists", s.requireAdmin(s.adminSpotifySearch))
	mux.HandleFunc("POST /admin/spotify/crawl", s.requireAdmin(s.adminSpotifyCrawl))
	mux.HandleFunc("GET /admin/spotify/albums", s.requireAdmin(s.adminSpotifyAlbumSearch))
	mux.HandleFunc("POST /admin/spotify/crawl-album", s.requireAdmin(s.adminSpotifyCrawlAlbum))

	// Admin 신보 체크 — DB 보유 아티스트의 새 앨범을 배치로 감지해 자동 추가
	mux.HandleFunc("GET /admin/spotify/releases-status", s.requireAdmin(s.adminReleasesStatus))
	mux.HandleFunc("POST /admin/spotify/check-releases", s.requireAdmin(s.adminCheckReleases))

	// Admin Apple Music 크롤링 — Spotify 계정이 막힌 동안 관리자 페이지가 쓰는 수집 경로
	mux.HandleFunc("GET /admin/apple/artists", s.requireAdmin(s.adminAppleArtistSearch))
	mux.HandleFunc("POST /admin/apple/crawl", s.requireAdmin(s.adminAppleCrawl))
	mux.HandleFunc("GET /admin/apple/albums", s.requireAdmin(s.adminAppleAlbumSearch))
	mux.HandleFunc("POST /admin/apple/crawl-album", s.requireAdmin(s.adminAppleCrawlAlbum))
	mux.HandleFunc("POST /admin/apple/check-releases", s.requireAdmin(s.adminAppleCheckReleases))
	mux.HandleFunc("POST /admin/notify/test", s.requireAdmin(s.adminNotifyTest))

	// Admin 트랙 동기화 — batch-backfill track lists for albums that lack them
	mux.HandleFunc("GET /admin/tracks/status", s.requireAdmin(s.adminTracksStatus))
	mux.HandleFunc("POST /admin/tracks/backfill", s.requireAdmin(s.adminTracksBackfill))

	mux.HandleFunc("GET /openapi.json", serveSpec)
	mux.HandleFunc("GET /swagger/", swaggerUI)

	// apple_type 컬럼 도입 시점 백필: 이미 링크된 앨범 유형을 기동 직후 한 번 채운다. 다 차면 no-op.
	go func() {
		if !appleConfigured() {
			return
		}
		if n, err := s.backfillAppleTypes(ctx, 5000); err != nil {
			log.Printf("apple_type 백필 중단(%d개 채움): %v", n, err)
		} else if n > 0 {
			log.Printf("apple_type 백필 %d개", n)
		}
	}()
	go s.scheduleReleaseSweep(ctx)
	go s.schedulePurge(ctx)

	log.Printf("listening on :%s  (swagger: http://localhost:%s/swagger/)", port, port)
	srv := &http.Server{Addr: ":" + port, Handler: logRequests(mux), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// ensureAuthSchema creates the users/favorites tables and runs idempotent
// migrations on the crawler-owned albums/artists tables (safe to run on every boot).
func (s *server) ensureAuthSchema(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			nickname TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL DEFAULT 'user',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		-- Only the SHA-256 of each refresh token is stored; rotation revokes the
		-- old row on every use so a replayed token is detectable.
		CREATE TABLE IF NOT EXISTS refresh_tokens (
			id BIGSERIAL PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			token_hash TEXT NOT NULL UNIQUE,
			expires_at TIMESTAMPTZ NOT NULL,
			revoked_at TIMESTAMPTZ,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_refresh_tokens_user ON refresh_tokens(user_id);
		-- 프로필 공개 스위치 하나로 남에게 보이는 활동을 전부 여닫는다: 끄면 공개
		-- 프로필에 닉네임과 가입일만 남는다 (평가 목록·평가/댓글 집계 전부 차단).
		-- 팔로우·즐겨찾기는 애초에 공개 엔드포인트가 없어 이 플래그와 무관하게 비공개다.
		-- 기본은 공개 — 기존 사용자의 프로필이 마이그레이션만으로 비어버리면 안 된다.
		ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS profile_public BOOLEAN NOT NULL DEFAULT true;
		-- 닉네임을 본인이 정했는지. 첫 로그인 직후엔 카카오 프로필 이름이 그대로 들어가
		-- 있을 뿐이라 "설정함"으로 볼 수 없다. 기존 유저는 다시 온보딩을 보면 안 되므로
		-- DEFAULT true로 추가해 백필한 뒤, 신규 행을 위해 기본값을 false로 낮춘다.
		ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS nickname_set BOOLEAN NOT NULL DEFAULT true;
		ALTER TABLE IF EXISTS users ALTER COLUMN nickname_set SET DEFAULT false;
		-- 닉네임 중복 금지. nickname_set인 행에만 걸어 카카오가 준 이름이 이미 쓰이고
		-- 있어도 첫 로그인 INSERT가 실패하지 않게 한다 — 온보딩에서 고유한 값을 받는다.
		-- 인덱스 생성 전에 기존 중복을 한 번 정리한다(먼저 가입한 사람이 원본 유지).
		-- ponytail: 접미사가 또 겹치면 인덱스 생성이 실패한다. id 뒤 4자리라 사실상
		-- 안 겹치고, 겹치면 부팅 로그에 23505가 그대로 뜨니 그때 수동 정리.
		UPDATE users u SET nickname = left(u.nickname, 15) || '-' || right(u.id, 4)
		FROM (
			SELECT id, row_number() OVER (PARTITION BY lower(nickname) ORDER BY created_at, id) AS rn
			FROM users WHERE nickname_set AND nickname <> ''
		) d
		WHERE u.id = d.id AND d.rn > 1;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_users_nickname
			ON users (lower(nickname)) WHERE nickname_set AND nickname <> '';
		-- 이메일 가입자만 채운다(카카오 가입자는 NULL). email은 normalizeEmail로 소문자 저장.
		ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS email TEXT;
		ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS password_hash TEXT;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email ON users (email) WHERE email IS NOT NULL;
		-- 프로필 이미지(avatar.go). users에는 avatar_url 버전용 시각만 두고 바이트는 따로 둔다.
		ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS avatar_updated_at TIMESTAMPTZ;
		-- 탈퇴 신청 뒤 영구 삭제할 시각(withdraw.go). NULL이면 탈퇴 신청이 없다.
		ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS delete_after TIMESTAMPTZ;
		CREATE TABLE IF NOT EXISTS user_avatars (
			user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			data BYTEA NOT NULL,
			content_type TEXT NOT NULL
		);
		-- 이메일 인증 코드. 이메일·용도(signup/reset)마다 하나만 두고 재발송하면 덮어쓴다. 코드 원문은 저장하지 않는다.
		CREATE TABLE IF NOT EXISTS email_codes (
			email TEXT NOT NULL,
			purpose TEXT NOT NULL,
			code_hash TEXT NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL,
			attempts SMALLINT NOT NULL DEFAULT 0,
			sent_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (email, purpose)
		);
		CREATE TABLE IF NOT EXISTS favorites (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			album_id TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (user_id, album_id)
		);
		-- score is in half-stars: 1..10 == 0.5..5.0 stars.
		CREATE TABLE IF NOT EXISTS ratings (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			album_id TEXT NOT NULL,
			score SMALLINT NOT NULL CHECK (score BETWEEN 1 AND 10),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (user_id, album_id)
		);
		-- PK is (user_id, album_id); the rating_avg/rating_count aggregates look up by album.
		CREATE INDEX IF NOT EXISTS idx_ratings_album ON ratings(album_id);
		-- artist_id has no FK: the crawler owns artists and rewrites it freely.
		CREATE TABLE IF NOT EXISTS follows (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			artist_id TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (user_id, artist_id)
		);
		-- One row per user per album: the count is people, not clicks.
		CREATE TABLE IF NOT EXISTS not_hiphop_reports (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			album_id TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (user_id, album_id)
		);
		CREATE INDEX IF NOT EXISTS idx_not_hiphop_album ON not_hiphop_reports(album_id);
		-- "앨범명 좀 바꿔주세요" — 같은 모양의 플래그 테이블. 한글 표시 이름이 필요한
		-- 앨범을 사용자가 눌러 쌓아두면 관리자가 모아 보고 display_name을 채운다.
		CREATE TABLE IF NOT EXISTS rename_requests (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			album_id TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (user_id, album_id)
		);
		CREATE INDEX IF NOT EXISTS idx_rename_requests_album ON rename_requests(album_id);
		-- parent_id NULL = top-level; replies are capped at one level in the handler.
		CREATE TABLE IF NOT EXISTS comments (
			id BIGSERIAL PRIMARY KEY,
			album_id TEXT NOT NULL,
			user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
			parent_id BIGINT REFERENCES comments(id) ON DELETE CASCADE,
			body TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			deleted_at TIMESTAMPTZ
		);
		-- 탈퇴(withdraw)로 users 행이 지워져도 남의 답글이 달린 댓글은 삭제 표시로 남아야 한다.
		-- CASCADE였던 기존 DB만 한 번 바꾼다. 매 부팅마다 FK를 다시 걸면 테이블 전체 검증이 돈다.
		DO $mig$ BEGIN
			IF EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'comments_user_id_fkey' AND confdeltype = 'c') THEN
				ALTER TABLE comments ALTER COLUMN user_id DROP NOT NULL;
				ALTER TABLE comments DROP CONSTRAINT comments_user_id_fkey;
				ALTER TABLE comments ADD CONSTRAINT comments_user_id_fkey
					FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL;
			END IF;
		END $mig$;
		CREATE INDEX IF NOT EXISTS idx_comments_album ON comments(album_id, id);
		CREATE INDEX IF NOT EXISTS idx_comments_parent ON comments(parent_id);
		ALTER TABLE IF EXISTS comments ADD COLUMN IF NOT EXISTS edited_at TIMESTAMPTZ;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;

		-- Normalize album↔artist into a many-to-many join (was albums.artist_id/artist_name).
		CREATE TABLE IF NOT EXISTS album_artists (
			album_id  TEXT NOT NULL,
			artist_id TEXT NOT NULL,
			position  INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (album_id, artist_id)
		);
		CREATE INDEX IF NOT EXISTS idx_album_artists_artist ON album_artists(artist_id);

		-- Per-album track lists pulled from Spotify (관리자 트랙 동기화). artists is a
		-- JSONB array [{id,name}] in credit order, features included — kept inline
		-- instead of normalized so feature-only artists don't pollute the artists table.
		CREATE TABLE IF NOT EXISTS tracks (
			album_id TEXT NOT NULL,
			id TEXT NOT NULL,
			disc_number INTEGER NOT NULL DEFAULT 1,
			track_number INTEGER NOT NULL DEFAULT 0,
			name TEXT NOT NULL,
			duration_ms INTEGER,
			explicit BOOLEAN NOT NULL DEFAULT false,
			spotify_url TEXT,
			artists JSONB NOT NULL DEFAULT '[]',
			PRIMARY KEY (album_id, id)
		);
		CREATE INDEX IF NOT EXISTS idx_tracks_album ON tracks(album_id, disc_number, track_number);
		-- Set once a sync attempt completed (even with 0 tracks); NULL = 백필 대기.
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS tracks_synced_at TIMESTAMPTZ;
		-- 트랙 한글 표시 이름: admin-curated, 동기화(백필)는 절대 덮어쓰지 않는다.
		ALTER TABLE IF EXISTS tracks ADD COLUMN IF NOT EXISTS display_name TEXT;

		-- 앨범 full object 메타 (2026-02 API 개편 후 label/popularity는 죽었고,
		-- copyrights ℗ 문구가 레이블명이 남는 유일한 자리다). GET /albums/{id}를
		-- 이미 호출하는 트랙 동기화·앨범 단건 추가가 공짜로 채운다.
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS upc TEXT;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS copyrights JSONB;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS release_date_precision TEXT;
		-- Apple Music 연동 (apple.go): UPC로 찾은 Apple 앨범 id와 거기서 온 레이블·장르.
		-- apple_checked_at은 조회 시도 스탬프 (미발견도 찍힘 = 재조회 안 함).
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS apple_id TEXT;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS apple_checked_at TIMESTAMPTZ;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS label TEXT;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS genres TEXT[];
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS copyright TEXT;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS content_rating TEXT;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS editorial_notes TEXT;
		-- Apple 스토어 등록 유형(album/ep/single). 이름 접미어 " - EP"/" - Single"에서 뽑는다.
		-- Spotify는 EP를 single로 뭉개고 트랙 수 휴리스틱은 3트랙 싱글·7트랙+ 정규를 틀리므로 이 값이 우선.
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS apple_type TEXT;
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS apple_id TEXT;
		-- 신보 체크: 아티스트별 마지막 확인 시각. NULL = 아직 한 번도 안 봄.
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS releases_checked_at TIMESTAMPTZ;

		-- 신보 감시 플래그: 신보 체크는 이 플래그가 켜진 아티스트만 본다. position=0
		-- 휴리스틱만으로는 콜라보/컴필 싱글(스노우볼 프로젝트, 월간 윤종신 등)의 첫
		-- 크레딧으로 들어온 비힙합 아티스트가 뚫려서(프로드에서 실제 발생) 명시
		-- 플래그로 전환. 컬럼 신설 시 1회만 시드: 대표 크레딧 앨범 3개 이상 보유
		-- 아티스트(사실상 로스터) — 이후 값은 관리자 토글이 소유하므로 재실행 금지.
		DO $$
		BEGIN
			IF EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'artists')
			   AND NOT EXISTS (SELECT 1 FROM information_schema.columns
			                   WHERE table_name = 'artists' AND column_name = 'releases_watch') THEN
				ALTER TABLE artists ADD COLUMN releases_watch BOOLEAN NOT NULL DEFAULT false;
				UPDATE artists a SET releases_watch = true
				WHERE (SELECT COUNT(*) FROM album_artists aa JOIN albums al ON al.id = aa.album_id
				       WHERE aa.artist_id = a.id AND aa.position = 0 AND al.deleted_at IS NULL) >= 3;
			END IF;
		END $$;

		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS image_url TEXT;
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS genres TEXT[];
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS spotify_url TEXT;
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS aliases TEXT[];
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS followers INTEGER;
		-- 한글 표시 이름: admin-curated, never written by the crawler (Spotify only
		-- returns the label-registered, usually English, name).
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS display_name TEXT;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS display_name TEXT;
		-- 관리자가 원제/발매일/유형/트랙 수를 손본 시각. Spotify 발매일이 실제와 다른
		-- 앨범이 있어서 두는데, NOT NULL이면 재동기화·크롤러 upsert가 그 행을 건너뛴다.
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS info_edited_at TIMESTAMPTZ;
		-- 관리자가 크레딧 아티스트를 바꾼 시각. NOT NULL이면 재동기화가 album_artists를 다시 쓰지 않는다.
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS artists_edited_at TIMESTAMPTZ;

		-- 수상 경력 (관리자 입력). 앨범 또는 아티스트 중 정확히 하나에 붙는다.
		-- FK CASCADE: 앨범/아티스트 hard delete·병합 삭제 때 같이 사라진다 (병합은 먼저 재지정).
		CREATE TABLE IF NOT EXISTS awards (
			id BIGSERIAL PRIMARY KEY,
			album_id TEXT REFERENCES albums(id) ON DELETE CASCADE,
			artist_id TEXT REFERENCES artists(id) ON DELETE CASCADE,
			host TEXT NOT NULL,
			name TEXT NOT NULL,
			year INTEGER,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			CHECK ((album_id IS NULL) <> (artist_id IS NULL))
		);
		CREATE INDEX IF NOT EXISTS idx_awards_album ON awards(album_id);
		CREATE INDEX IF NOT EXISTS idx_awards_artist ON awards(artist_id);

		-- 아티스트 담벼락: 답글·수정 없는 한 줄 메시지라 앨범 comments와 따로 둔다.
		-- 아티스트 hard delete 때 같이 지워지고, 병합 때는 mergeArtists가 master로 옮긴다.
		CREATE TABLE IF NOT EXISTS artist_wall_posts (
			id BIGSERIAL PRIMARY KEY,
			artist_id TEXT NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			body TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_artist_wall_posts_artist ON artist_wall_posts(artist_id, id);
		ALTER TABLE IF EXISTS artist_wall_posts ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;
		CREATE INDEX IF NOT EXISTS idx_artist_wall_posts_quota ON artist_wall_posts(artist_id, user_id, created_at);
		CREATE INDEX IF NOT EXISTS idx_artist_wall_posts_user ON artist_wall_posts(user_id, id);
		-- "아티스트 본인입니다" 신청. 사용자당 한 건이고 approved일 때만 담벼락에 인증 표시가 붙는다.
		-- 한 아티스트에 여러 사용자가 붙을 수 있다 (크루 멤버 등, 관리자가 판단).
		CREATE TABLE IF NOT EXISTS artist_claims (
			user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			artist_id TEXT NOT NULL REFERENCES artists(id) ON DELETE CASCADE,
			status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
			note TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			reviewed_at TIMESTAMPTZ
		);
		CREATE INDEX IF NOT EXISTS idx_artist_claims_status ON artist_claims(status, created_at);

		-- 인스타그램 게시(instagram.go). 아이디는 관리자가 넣고 크롤러는 건드리지 않는다.
		ALTER TABLE IF EXISTS artists ADD COLUMN IF NOT EXISTS instagram_username TEXT;
		-- 올린 글은 앨범을 지워도 인스타그램에 남으므로 albums FK를 걸지 않는다.
		CREATE TABLE IF NOT EXISTS instagram_posts (
			id BIGSERIAL PRIMARY KEY,
			album_id TEXT NOT NULL,
			kind TEXT NOT NULL CHECK (kind IN ('new','anniversary')),
			media_id TEXT NOT NULL,
			permalink TEXT NOT NULL DEFAULT '',
			caption TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);

		-- Denormalized aggregates on albums. The list query sorts by these, so as
		-- correlated subqueries they were computed for every matching row before
		-- LIMIT; as columns the sort reads them straight off the row (and the index
		-- below). rating_sum is in half-stars, like ratings.score.
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS rating_count INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS rating_sum INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE IF EXISTS albums ADD COLUMN IF NOT EXISTS comment_count INTEGER NOT NULL DEFAULT 0;
		CREATE INDEX IF NOT EXISTS idx_albums_popular ON albums (rating_count DESC, id);

		-- Counters are maintained by triggers, NOT by the handlers: ratings/comments
		-- also disappear through paths the API never sees — the users FK cascade and
		-- the bulk deletes in deleteArtist(mode=hard). A trigger catches all of them.
		CREATE OR REPLACE FUNCTION albums_rating_counters() RETURNS trigger AS $fn$
		BEGIN
			IF TG_OP = 'INSERT' THEN
				UPDATE albums SET rating_count = rating_count + 1, rating_sum = rating_sum + NEW.score
				 WHERE id = NEW.album_id;
			ELSIF TG_OP = 'UPDATE' THEN -- re-rating: the row stays, only the score moves
				UPDATE albums SET rating_sum = rating_sum - OLD.score + NEW.score
				 WHERE id = NEW.album_id;
			ELSE
				UPDATE albums SET rating_count = rating_count - 1, rating_sum = rating_sum - OLD.score
				 WHERE id = OLD.album_id;
			END IF;
			RETURN NULL;
		END $fn$ LANGUAGE plpgsql;

		-- Comments are soft-deleted, so "removed" is an UPDATE of deleted_at.
		CREATE OR REPLACE FUNCTION albums_comment_counters() RETURNS trigger AS $fn$
		BEGIN
			IF TG_OP = 'INSERT' THEN
				IF NEW.deleted_at IS NULL THEN
					UPDATE albums SET comment_count = comment_count + 1 WHERE id = NEW.album_id;
				END IF;
			ELSIF TG_OP = 'UPDATE' THEN
				IF OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL THEN
					UPDATE albums SET comment_count = comment_count - 1 WHERE id = NEW.album_id;
				ELSIF OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL THEN
					UPDATE albums SET comment_count = comment_count + 1 WHERE id = NEW.album_id;
				END IF;
			ELSIF OLD.deleted_at IS NULL THEN
				UPDATE albums SET comment_count = comment_count - 1 WHERE id = OLD.album_id;
			END IF;
			RETURN NULL;
		END $fn$ LANGUAGE plpgsql;

		CREATE OR REPLACE TRIGGER trg_ratings_counters
			AFTER INSERT OR UPDATE OF score OR DELETE ON ratings
			FOR EACH ROW EXECUTE FUNCTION albums_rating_counters();
		CREATE OR REPLACE TRIGGER trg_comments_counters
			AFTER INSERT OR UPDATE OF deleted_at OR DELETE ON comments
			FOR EACH ROW EXECUTE FUNCTION albums_comment_counters();

		-- 관리자가 지운 앨범은 행을 지우고 id만 여기 남긴다. 크롤러는 DB에 없는 앨범을 새 앨범으로
		-- 받기 때문에, 이 기록이 없으면 다음 신보 체크에서 같은 앨범이 다시 들어온다.
		CREATE TABLE IF NOT EXISTS album_tombstones (
			id TEXT PRIMARY KEY,
			apple_id TEXT,
			name TEXT NOT NULL DEFAULT '',
			artists TEXT NOT NULL DEFAULT '',
			deleted_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_album_tombstones_apple ON album_tombstones(apple_id) WHERE apple_id IS NOT NULL;

		-- 앨범을 넣는 경로가 Spotify 크롤, Apple 크롤, 관리자 수동 추가, Node 크롤러로 넷이라
		-- 삭제 기록과 Instrumental 앨범은 DB에서 한 번에 거른다. "3Songs & Instrumentals"처럼
		-- 보컬곡과 묶인 앨범은 받는다.
		DROP TRIGGER IF EXISTS trg_albums_hide_instrumental ON albums;
		DROP FUNCTION IF EXISTS albums_hide_instrumental();
		CREATE OR REPLACE FUNCTION albums_insert_guard() RETURNS trigger AS $fn$
		BEGIN
			IF EXISTS (SELECT 1 FROM album_tombstones t
			           WHERE t.id = NEW.id OR (NEW.apple_id IS NOT NULL AND t.apple_id = NEW.apple_id)) THEN
				RETURN NULL;
			END IF;
			IF NEW.name ~* 'instrumental'
			   AND NEW.name !~* '(&|\+| and )\s*instrumental|instrumentals?\s*(&|\+| and)' THEN
				RETURN NULL;
			END IF;
			RETURN NEW;
		END $fn$ LANGUAGE plpgsql;
		CREATE OR REPLACE TRIGGER trg_albums_insert_guard
			BEFORE INSERT ON albums
			FOR EACH ROW EXECUTE FUNCTION albums_insert_guard();

		-- 위에서 앨범 행이 걸러져도 크롤 코드는 이어서 크레딧과 트랙을 넣는다. 두 테이블에 albums FK가
		-- 없어서 그대로 두면 고아 행이 남으니, 앨범이 없으면 조용히 버린다.
		CREATE OR REPLACE FUNCTION skip_without_album() RETURNS trigger AS $fn$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM albums WHERE id = NEW.album_id) THEN
				RETURN NULL;
			END IF;
			RETURN NEW;
		END $fn$ LANGUAGE plpgsql;
		CREATE OR REPLACE TRIGGER trg_album_artists_need_album
			BEFORE INSERT ON album_artists
			FOR EACH ROW EXECUTE FUNCTION skip_without_album();
		CREATE OR REPLACE TRIGGER trg_tracks_need_album
			BEFORE INSERT ON tracks
			FOR EACH ROW EXECUTE FUNCTION skip_without_album();

		-- Reconcile on boot: backfills the columns the first time and self-heals any
		-- drift afterwards (a trigger added mid-flight, a manual SQL fix). Touches
		-- only rows that are actually wrong, so a healthy DB writes nothing.
		-- ponytail: full albums scan per boot — move behind a version flag if the
		-- table ever grows past "starts in well under a second".
		UPDATE albums a SET rating_count = t.rc, rating_sum = t.rs, comment_count = t.cc
		FROM (
			SELECT al.id,
			       (SELECT count(*) FROM ratings r WHERE r.album_id = al.id)::int AS rc,
			       (SELECT COALESCE(sum(r.score), 0) FROM ratings r WHERE r.album_id = al.id)::int AS rs,
			       (SELECT count(*) FROM comments c WHERE c.album_id = al.id AND c.deleted_at IS NULL)::int AS cc
			FROM albums al
		) t
		WHERE a.id = t.id
		  AND (a.rating_count, a.rating_sum, a.comment_count) IS DISTINCT FROM (t.rc, t.rs, t.cc);

		-- Backfill the legacy single-artist column into the join table. We DON'T drop
		-- the old artist_id/artist_name columns: artist_name still holds the only record
		-- of featured artists (they never had IDs), so keeping it avoids data loss and
		-- lets an old API image roll back. We just relax NOT NULL so the normalized
		-- crawler/API can ignore them. A re-crawl repopulates album_artists with real
		-- IDs for every credited artist; the dead columns can be dropped later.
		DO $$
		BEGIN
			IF EXISTS (SELECT 1 FROM information_schema.columns
			           WHERE table_name = 'albums' AND column_name = 'artist_id') THEN
				INSERT INTO album_artists(album_id, artist_id, position)
				SELECT id, artist_id, 0 FROM albums WHERE artist_id IS NOT NULL AND artist_id <> ''
				ON CONFLICT DO NOTHING;
				ALTER TABLE albums ALTER COLUMN artist_id DROP NOT NULL;
				ALTER TABLE albums ALTER COLUMN artist_name DROP NOT NULL;
			END IF;
		END $$;`)
	return err
}

func parseAdminIDs(csv string) map[string]bool {
	ids := map[string]bool{}
	for _, id := range strings.Split(csv, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids[id] = true
		}
	}
	return ids
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decode reads a JSON body into dst; on failure it writes 400 and returns false.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

// clampPage reads limit/offset query params with sane defaults and bounds.
func clampPage(r *http.Request) (limit, offset int) {
	limit = queryInt(r, "limit", 50)
	if limit < 1 || limit > 200 {
		limit = 50
	}
	offset = queryInt(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	return
}

func queryInt(r *http.Request, key string, def int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
		return n
	}
	return def
}

func queryIntPtr(r *http.Request, key string) *int {
	if n, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
		return &n
	}
	return nil
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		log.Printf("%s %s", r.Method, r.URL.Path)
	})
}
