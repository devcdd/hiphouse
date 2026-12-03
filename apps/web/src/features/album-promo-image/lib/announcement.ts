import type { Album } from '@/entities/album'
import { displayName } from '@/shared/lib/displayName'

const SITE = 'https://hiphouse.kr'

// 연도나 연월만 아는 발매일은 아는 데까지만 적는다.
function releaseDateLine(date: string | null): string {
  const [y, m, d] = (date ?? '').split('-')
  return [y && `${y}년`, m && `${m}월`, d && `${d}일`].filter(Boolean).join(' ')
}

function savedHandles(album: Album): string[] {
  return album.artists.map((a) => a.instagram_username).filter((h): h is string => !!h)
}

// 인스타그램 게시글 본문. mentions를 안 주면 아티스트에 저장된 아이디를 앨범 크레딧 순서대로 멘션한다.
export function announcementText(album: Album, mentions: string[] = savedHandles(album)): string {
  const artist = album.artists.map(displayName).join(', ')
  const date = releaseDateLine(album.release_date)

  return [
    `${displayName(album)} - ${artist}`,
    ...(date ? [date] : []),
    ...(mentions.length ? [mentions.map((m) => `@${m}`).join(' ')] : []),
    '',
    '힙합 앨범 커뮤니티, 힙집에서 평가를 남겨주세요.',
    `${SITE}/albums/${encodeURIComponent(album.id)}`,
  ].join('\n')
}
