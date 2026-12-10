import { apiGet, apiPostForm } from '@/shared/api/client'

export type InstagramPostKind = 'new' | 'anniversary'

// Mirrors the Go `InstagramPost` struct (apps/api/instagram.go).
export interface InstagramPost {
  id: number
  album_id: string
  kind: InstagramPostKind
  media_id: string
  permalink: string // 게시 직후 조회에 실패하면 빈 문자열
  created_at: string // ISO 8601 (UTC)
}

export interface InstagramPosts {
  configured: boolean // 서버에 계정 id와 토큰이 설정돼 있는지
  posts: InstagramPost[]
}

export const INSTAGRAM_POSTS_KEY = ['instagram-posts']
export const INSTAGRAM_CAPTION_MAX = 2200
export const INSTAGRAM_MAX_TAGS = 20 // 서버 igMaxTags와 같은 값

// Mirrors the Go `FeaturedArtist` struct (apps/api/tracks.go).
export interface FeaturedArtist {
  id: string
  name: string
  display_name: string | null
  instagram_username: string | null
  registered: boolean // artists 테이블에 있어야 아이디를 저장할 수 있다
}

export function fetchFeaturedArtists(albumId: string): Promise<FeaturedArtist[]> {
  return apiGet<FeaturedArtist[]>(`/albums/${encodeURIComponent(albumId)}/featured-artists`)
}

export function fetchInstagramPosts(): Promise<InstagramPosts> {
  return apiGet<InstagramPosts>('/admin/instagram/posts')
}

// 이 앨범을 이미 올렸는지 찾는다. 기념일 게시물은 해마다 다시 올리므로 올해 올린 것만 센다.
export function findInstagramPost(
  posts: InstagramPost[] | undefined,
  albumId: string,
  kind: InstagramPostKind,
): InstagramPost | undefined {
  const thisYear = new Date().getFullYear()
  return posts?.find(
    (p) =>
      p.album_id === albumId && p.kind === kind && (kind === 'new' || new Date(p.created_at).getFullYear() === thisYear),
  )
}

// 실제 계정에 바로 올라간다. images는 JPEG여야 하고 보낸 순서가 캐러셀 순서다. tags는 첫 장에 붙는 사람 태그다.
export function publishInstagramPost(body: {
  albumId: string
  kind: InstagramPostKind
  caption: string
  tags: string[]
  images: Blob[]
}): Promise<InstagramPost> {
  const form = new FormData()
  form.set('album_id', body.albumId)
  form.set('kind', body.kind)
  form.set('caption', body.caption)
  for (const tag of body.tags) form.append('tag', tag)
  body.images.forEach((image, i) => form.append('image', image, `${i + 1}.jpg`))
  return apiPostForm<InstagramPost>('/admin/instagram/posts', form)
}
