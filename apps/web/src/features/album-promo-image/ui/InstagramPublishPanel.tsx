import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LoaderCircle, RotateCcw, Send } from 'lucide-react'
import type { Album } from '@/entities/album'
import { InstagramHandleField } from '@/entities/artist'
import { displayName } from '@/shared/lib/displayName'
import { useToast } from '@/shared/ui/toast'
import {
  INSTAGRAM_CAPTION_MAX,
  INSTAGRAM_POSTS_KEY,
  fetchInstagramPosts,
  findInstagramPost,
  publishInstagramPost,
} from '../api/instagramApi'
import { announcementText } from '../lib/announcement'
import { toJpeg } from '../lib/toJpeg'
import styles from './InstagramPublishPanel.module.css'

function handlesOf(album: Album): Record<string, string | null> {
  return Object.fromEntries(album.artists.map((a) => [a.id, a.instagram_username]))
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

  const [handles, setHandles] = useState(() => handlesOf(album))
  useEffect(() => setHandles(handlesOf(album)), [album])
  const tags = album.artists.map((a) => handles[a.id]).filter((h): h is string => !!h)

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
  const unavailable = status.data?.configured === false

  return (
    <>
      <section className={styles.panel} aria-label="인스타그램 게시">
        <p className={styles.heading}>
          <Send size={16} strokeWidth={2.2} />
          인스타그램 게시
        </p>

        {album.artists.length > 0 && (
          <ul className={styles.artists}>
            {album.artists.map((a) => (
              <li key={a.id} className={styles.artist}>
                <span className={styles.artistName}>{displayName(a)}</span>
                <InstagramHandleField
                  artistId={a.id}
                  username={handles[a.id] ?? null}
                  onSaved={(username) => setHandles((prev) => ({ ...prev, [a.id]: username }))}
                />
              </li>
            ))}
          </ul>
        )}
        <p className={styles.hint}>
          아이디를 저장한 아티스트는 첫 장에 사람 태그로 붙고 문구에 멘션됩니다. 비공개 계정은 태그할 수 없습니다.
        </p>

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
          disabled={busy || publish.isPending || tooLong || unavailable || !status.data}
        >
          {publish.isPending ? <LoaderCircle size={16} className={styles.spin} /> : <Send size={16} strokeWidth={2.4} />}
          {publish.isPending ? '게시하는 중…' : posted ? '한 번 더 게시' : `인스타그램에 ${images.length}장 게시`}
        </button>
      </div>
    </>
  )
}
