import type { Album } from '@/entities/album'
import { displayName } from '@/shared/lib/displayName'

const SITE = 'https://hiphouse.kr'

// 연도나 연월만 아는 발매일은 아는 데까지만 적는다.
function releaseDateLine(date: string | null): string {
  const [y, m, d] = (date ?? '').split('-')
  return [y && `${y}년`, m && `${m}월`, d && `${d}일`].filter(Boolean).join(' ')
}

const BASE_TAGS = ['힙합', '힙합앨범', '힙합커뮤니티', '힙집']
const MAX_HASHTAGS = 30 // 인스타그램은 글 하나에 해시태그를 30개까지만 받는다.

// 해시태그는 글자, 숫자, 밑줄만 이어지므로 공백과 기호를 빼고 붙여 쓴다.
// "저스디스 (JUSTHIS)"처럼 괄호로 병기한 이름은 태그를 나누고, 괄호 속 피처링 표기는 버린다.
function hashtags(name: string): string[] {
  return name
    .split(/[()]/)
    .filter((part) => !/^\s*(feat|with|prod)\b/i.test(part))
    .map((part) => part.replace(/[^\p{L}\p{M}\p{N}_]/gu, ''))
    .filter(Boolean)
}

function hashtagLines(album: Album): string[] {
  const own = [...album.artists.map(displayName), displayName(album)].flatMap(hashtags)
  const line = (tags: string[]) => tags.map((t) => `#${t}`).join(' ')
  const unique = [...new Set(own)].slice(0, MAX_HASHTAGS - BASE_TAGS.length)
  return [line(BASE_TAGS), ...(unique.length ? [line(unique)] : [])]
}

function savedHandles(album: Album): string[] {
  return album.artists.map((a) => a.instagram_username).filter((h): h is string => !!h)
}

// 인스타그램 게시글 본문. mentions를 안 주면 아티스트에 저장된 아이디를 앨범 크레딧 순서대로 멘션한다.
export function announcementText(album: Album, mentions: string[] = savedHandles(album)): string {
  const artist = album.artists.map(displayName).join(', ')
  const date = releaseDateLine(album.release_date)

  return [
    `${artist} - ${displayName(album)}`,
    ...(date ? [date] : []),
    ...(mentions.length ? [mentions.map((m) => `@${m}`).join(' ')] : []),
    '',
    '힙합 앨범 커뮤니티, 힙집에서 평가를 남겨주세요.',
    `${SITE}/albums/${encodeURIComponent(album.id)}`,
    '',
    ...hashtagLines(album),
  ].join('\n')
}
