import type { Album, Track } from '@/entities/album'
import { displayName } from '@/shared/lib/displayName'
import { albumStats } from './albumStats'

const SITE = 'https://hiphouse.kr'

export interface AnnouncementOptions {
  // 발매 기념일 게시물이면 몇 주년인지. 없으면 신보 문구로 쓴다.
  anniversaryYears?: number
  // 문구에서 멘션할 인스타그램 아이디. 앨범 크레딧 순서대로 넘긴다.
  mentions?: string[]
}

// 인스타그램 게시글 본문. 곡 수나 재생 시간을 모르면(트랙 동기화 전) 그 항목만 뺀다.
export function announcementText(album: Album, tracks: Track[], opts: AnnouncementOptions = {}): string {
  const artist = album.artists.map(displayName).join(', ')
  const { count, minutes } = albumStats(album, tracks)
  const stats = [count > 0 ? `${count}곡` : '', minutes != null ? `${minutes}분` : ''].filter(Boolean).join(' · ')
  const mentions = (opts.mentions ?? []).map((m) => `@${m}`).join(' ')

  return [
    ...(opts.anniversaryYears ? [`${opts.anniversaryYears}년 전 오늘 발매`] : []),
    `${artist} – ${displayName(album)}`,
    ...(stats ? [stats] : []),
    ...(mentions ? [mentions] : []),
    '',
    '힙합 앨범 커뮤니티, 힙집에서 평가를 남겨주세요.',
    `${SITE}/albums/${encodeURIComponent(album.id)}`,
  ].join('\n')
}
