import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LoaderCircle, RotateCcw, Send } from 'lucide-react'
import type { Album } from '@/entities/album'
import { InstagramHandleField } from '@/entities/artist'
import { displayName } from '@/shared/lib/displayName'
import { useToast } from '@/shared/ui/toast'
import {
  INSTAGRAM_CAPTION_MAX,
  INSTAGRAM_MAX_TAGS,
  INSTAGRAM_POSTS_KEY,
  fetchFeaturedArtists,
  fetchInstagramPosts,
  findInstagramPost,
  publishInstagramPost,
} from '../api/instagramApi'
import { announcementText } from '../lib/announcement'
import { toJpeg } from '../lib/toJpeg'
import styles from './InstagramPublishPanel.module.css'

interface TagCandidate {
  id: string
  name: string
  featured: boolean
  registered: boolean
  saved: string | null
}

// 미리보기에 보이는 이미지를 그대로 인스타그램에 올린다. 누르면 공개 계정에 바로 게시되므로
// 문구와 태그할 계정을 이 자리에서 확인하고 고칠 수 있게 한다.
export function InstagramPublishPanel({
  album,
  anniversaryYears,
  images,
  busy,
}: {
  album: Album
  anniversaryYears?: number
  images: Blob[]
  busy: boolean // 이미지를 다시 그리는 중
}) {
  const qc = useQueryClient()
  const toast = useToast()
  const kind = anniversaryYears ? 'anniversary' : 'new'
  const status = useQuery({ queryKey: INSTAGRAM_POSTS_KEY, queryFn: fetchInstagramPosts })
  const posted = findInstagramPost(status.data?.posts, album.id, kind)
  const featured = useQuery({
    queryKey: ['album-featured-artists', album.id],
    queryFn: () => fetchFeaturedArtists(album.id),
  })

  const candidates: TagCandidate[] = [
    ...album.artists.map((a) => ({
      id: a.id,
      name: displayName(a),
      featured: false,
      registered: true,
      saved: a.instagram_username,
    })),
    ...(featured.data ?? []).map((a) => ({
      id: a.id,
      name: displayName(a),
      featured: true,
      registered: a.registered,
      saved: a.instagram_username,
    })),
  ]

  // 저장 직후나 artists 테이블에 없어 이번 게시에만 쓰는 아이디는 응답을 다시 받기 전까지 여기 둔다.
  const [edited, setEdited] = useState<Record<string, string | null>>({})
  // 기본은 모두 태그하고, 체크를 푼 아티스트만 기억한다.
  const [excluded, setExcluded] = useState<Set<string>>(() => new Set())
  useEffect(() => {
    setEdited({})
    setExcluded(new Set())
  }, [album.id])

  const handleOf = (c: TagCandidate) => (c.id in edited ? edited[c.id] : c.saved)
  const tags = [
    ...new Set(
      candidates.filter((c) => !excluded.has(c.id)).map(handleOf).filter((h): h is string => !!h),
    ),
  ]
  const toggle = (id: string, on: boolean) =>
    setExcluded((prev) => {
      const next = new Set(prev)
      if (on) next.delete(id)
      else next.add(id)
      return next
    })

  const suggested = useMemo(
    () => announcementText(album, tags),
    // tags는 매번 새 배열이라 내용으로 비교한다.
    [album, tags.join(' ')],
  )
  // 손대기 전에는 아이디를 고칠 때마다 멘션이 따라 바뀌어야 해서, 직접 고친 문구만 따로 든다.
  const [draft, setDraft] = useState<string | null>(null)
  const caption = draft ?? suggested

  const publish = useMutation({
    mutationFn: async () =>
      publishInstagramPost({
        albumId: album.id,
        kind,
        caption,
        tags,
        images: await Promise.all(images.map(toJpeg)),
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: INSTAGRAM_POSTS_KEY })
      toast('인스타그램에 게시했습니다')
    },
    // 게시가 됐는데 응답만 못 받았을 수 있어서 기록을 다시 읽는다.
    onError: () => qc.invalidateQueries({ queryKey: INSTAGRAM_POSTS_KEY }),
  })

  const tooLong = caption.length > INSTAGRAM_CAPTION_MAX
  const tooManyTags = tags.length > INSTAGRAM_MAX_TAGS
  const unavailable = status.data?.configured === false

  return (
    <>
      <section className={styles.panel} aria-label="인스타그램 게시">
        <p className={styles.heading}>
          <Send size={16} strokeWidth={2.2} />
          인스타그램 게시
        </p>

        {candidates.length > 0 && (
          <ul className={styles.artists}>
            {candidates.map((c) => {
              const handle = handleOf(c)
              return (
                <li key={c.id} className={styles.artist}>
                  <label className={styles.artistName} title={c.name}>
                    <input
                      type="checkbox"
                      className={styles.check}
                      checked={!!handle && !excluded.has(c.id)}
                      disabled={!handle}
                      onChange={(e) => toggle(c.id, e.target.checked)}
                    />
                    <span className={styles.nameText}>{c.name}</span>
                    {c.featured && <span className={styles.badge}>피처링</span>}
                  </label>
                  {c.registered ? (
                    <InstagramHandleField
                      artistId={c.id}
                      username={handle ?? null}
                      onSaved={(username) => setEdited((prev) => ({ ...prev, [c.id]: username }))}
                    />
                  ) : (
                    <label className={styles.onceField}>
                      <span className={styles.at} aria-hidden>
                        @
                      </span>
                      <input
                        className={styles.onceInput}
                        value={handle ?? ''}
                        onChange={(e) => {
                          const v = e.target.value.trim().replace(/^@/, '')
                          setEdited((prev) => ({ ...prev, [c.id]: v || null }))
                        }}
                        placeholder="이번 게시에만 쓸 아이디"
                        aria-label={`${c.name} 인스타그램 아이디`}
                        title="사이트에 등록되지 않은 아티스트라 아이디를 저장하지 않습니다"
                        autoCapitalize="none"
                        autoCorrect="off"
                        spellCheck={false}
                      />
                    </label>
                  )}
                </li>
              )
            })}
          </ul>
        )}
        <p className={styles.hint}>
          체크한 아티스트는 첫 장에 사람 태그로 붙고 문구에 멘션됩니다. 비공개 계정은 태그할 수 없습니다.
          {featured.isError && ' 피처링 아티스트를 불러오지 못했습니다.'}
        </p>
        {tooManyTags && (
          <p className={styles.error}>
            사람 태그는 {INSTAGRAM_MAX_TAGS}명까지 붙일 수 있습니다. 지금 {tags.length}명이 체크돼 있습니다.
          </p>
        )}

        <div className={styles.captionHead}>
          <label htmlFor={`ig-caption-${album.id}`} className={styles.label}>
            문구
          </label>
          {draft !== null && (
            <button type="button" className={styles.reset} onClick={() => setDraft(null)}>
              <RotateCcw size={13} strokeWidth={2.2} />
              기본 문구로
            </button>
          )}
          <span className={tooLong ? `${styles.count} ${styles.over}` : styles.count}>
            {caption.length}/{INSTAGRAM_CAPTION_MAX}
          </span>
        </div>
        <textarea
          id={`ig-caption-${album.id}`}
          className={styles.caption}
          value={caption}
          onChange={(e) => setDraft(e.target.value)}
          rows={8}
        />

        {posted && (
          <p className={styles.notice}>
            {new Date(posted.created_at).toLocaleDateString('ko-KR', { month: 'long', day: 'numeric' })}에 이미
            게시했습니다.
            {posted.permalink && (
              <a href={posted.permalink} target="_blank" rel="noreferrer" className={styles.link}>
                게시물 보기
              </a>
            )}
          </p>
        )}
        {unavailable && (
          <p className={styles.notice}>
            서버에 INSTAGRAM_USER_ID와 INSTAGRAM_ACCESS_TOKEN이 없어서 게시할 수 없습니다.
          </p>
        )}
        {publish.isError && <p className={styles.error}>{publish.error.message}</p>}
      </section>
      <div className={styles.bar}>
        <button
          type="button"
          className={styles.publish}
          onClick={() => publish.mutate()}
          disabled={busy || publish.isPending || tooLong || tooManyTags || unavailable || !status.data}
        >
          {publish.isPending ? <LoaderCircle size={16} className={styles.spin} /> : <Send size={16} strokeWidth={2.4} />}
          {publish.isPending ? '게시하는 중…' : posted ? '한 번 더 게시' : `인스타그램에 ${images.length}장 게시`}
        </button>
      </div>
    </>
  )
}
