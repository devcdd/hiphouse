import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Search, X } from 'lucide-react'
import { AlbumCard, fetchAlbums, useOnThisDay, type Album } from '@/entities/album'
import { InstagramHandleField, useArtistSearch } from '@/entities/artist'
import {
  INSTAGRAM_POSTS_KEY,
  PromoImageButton,
  fetchInstagramPosts,
  findInstagramPost,
  type InstagramPost,
} from '@/features/album-promo-image'
import { Avatar } from '@/shared/ui/Avatar'
import { displayName } from '@/shared/lib/displayName'
import { useDebouncedValue } from '@/shared/lib/useDebouncedValue'
import { useInfiniteScroll } from '@/shared/lib/useInfiniteScroll'
import styles from './AdminPage.module.css'

type View = 'new' | 'anniversary' | 'artists'
const VIEWS: { key: View; label: string }[] = [
  { key: 'new', label: '신보' },
  { key: 'anniversary', label: 'N년 전 오늘' },
  { key: 'artists', label: '아티스트 아이디' },
]

function localDate(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

// 인스타그램 게시 탭. 게시를 누르면 홍보 이미지 창이 열리고, 거기서 문구와 태그를 확인한 뒤 올린다.
export function InstagramTab() {
  const [view, setView] = useState<View>('new')
  const status = useQuery({ queryKey: INSTAGRAM_POSTS_KEY, queryFn: fetchInstagramPosts })

  return (
    <div className={styles.aliasWrap}>
      <div className={styles.claimFilters} role="tablist" aria-label="게시 종류">
        {VIEWS.map((v) => (
          <button
            key={v.key}
            type="button"
            role="tab"
            aria-selected={v.key === view}
            className={v.key === view ? `${styles.claimFilter} ${styles.claimFilterActive}` : styles.claimFilter}
            onClick={() => setView(v.key)}
          >
            {v.label}
          </button>
        ))}
      </div>
      {status.data?.configured === false && (
        <p className={styles.tombHint}>
          서버에 INSTAGRAM_USER_ID와 INSTAGRAM_ACCESS_TOKEN이 없어서 게시할 수 없습니다. 아이디 입력은 할 수 있습니다.
        </p>
      )}
      {view === 'new' ? (
        <NewAlbums posts={status.data?.posts} />
      ) : view === 'anniversary' ? (
        <Anniversaries posts={status.data?.posts} />
      ) : (
        <ArtistHandles />
      )}
    </div>
  )
}

function NewAlbums({ posts }: { posts?: InstagramPost[] }) {
  // 키를 'albums'로 시작해서 아이디를 저장하면 다른 앨범 목록과 함께 다시 불린다.
  const { data, isLoading, error } = useQuery({
    queryKey: ['albums', 'instagram-new'],
    queryFn: () => fetchAlbums({ offset: 0 }),
  })
  if (isLoading) return <p className={styles.state}>불러오는 중…</p>
  if (error) return <p className={styles.state}>불러오기 실패: {String(error)}</p>
  return (
    <div className={styles.grid}>
      {data?.map((a) => (
        <Postable key={a.id} album={a} posted={findInstagramPost(posts, a.id, 'new')} />
      ))}
    </div>
  )
}

function Anniversaries({ posts }: { posts?: InstagramPost[] }) {
  const today = new Date()
  const { data, isLoading, error } = useOnThisDay(localDate(today))
  if (isLoading) return <p className={styles.state}>불러오는 중…</p>
  if (error) return <p className={styles.state}>불러오기 실패: {String(error)}</p>
  if (!data?.length) return <p className={styles.state}>오늘이 발매 기념일인 앨범이 없습니다.</p>
  return (
    <div className={styles.grid}>
      {data.map((a) => (
        <Postable
          key={a.id}
          album={a}
          years={a.release_date ? today.getFullYear() - Number(a.release_date.slice(0, 4)) : undefined}
          posted={findInstagramPost(posts, a.id, 'anniversary')}
        />
      ))}
    </div>
  )
}

function Postable({ album, years, posted }: { album: Album; years?: number; posted?: InstagramPost }) {
  return (
    <div className={styles.igItem}>
      <AlbumCard album={album} />
      <div className={styles.igActions}>
        <PromoImageButton
          album={album}
          options={years ? { anniversaryYears: years } : undefined}
          label={posted ? '다시 게시' : '게시'}
        />
        {years ? <span className={styles.igNote}>{years}년 전</span> : null}
        {posted &&
          (posted.permalink ? (
            <a href={posted.permalink} target="_blank" rel="noreferrer" className={styles.igPosted}>
              게시됨
            </a>
          ) : (
            <span className={styles.igPosted}>게시됨</span>
          ))}
      </div>
    </div>
  )
}

function ArtistHandles() {
  const [input, setInput] = useState('')
  const [missingOnly, setMissingOnly] = useState(false)
  const q = useDebouncedValue(input.trim(), 300)
  const { data, fetchNextPage, hasNextPage, isFetching, isLoading, error } = useArtistSearch(q)
  const artists = useMemo(
    () => (data?.pages.flat() ?? []).filter((a) => !missingOnly || !a.instagram_username),
    [data, missingOnly],
  )
  const sentinel = useInfiniteScroll<HTMLDivElement>(fetchNextPage, hasNextPage && !isFetching)

  return (
    <>
      <div className={styles.searchForm}>
        <Search size={15} className={styles.searchIcon} aria-hidden />
        <input
          className={styles.searchInput}
          value={input}
          onChange={(e) => setInput(e.target.value)}
          placeholder="아티스트 검색 (이름, 한글명 또는 연관검색어)"
          aria-label="아티스트 검색"
        />
        {input && (
          <button type="button" className={styles.clearBtn} onClick={() => setInput('')} aria-label="검색어 지우기">
            <X size={14} />
          </button>
        )}
      </div>
      <label className={styles.checkLabel}>
        <input
          type="checkbox"
          className={styles.check}
          checked={missingOnly}
          onChange={(e) => setMissingOnly(e.target.checked)}
        />
        아이디가 없는 아티스트만 보기
      </label>

      {error && <p className={styles.state}>불러오기 실패: {String(error)}</p>}
      {isLoading && <p className={styles.state}>불러오는 중…</p>}
      <div className={styles.rows}>
        {artists.map((a) => {
          const href = `/artists/${encodeURIComponent(a.id)}`
          return (
            <div key={a.id} className={`${styles.row} ${styles.igRow}`}>
              <Link to={href} className={styles.rowAvatarLink}>
                <Avatar src={a.image_url} name={displayName(a)} size={36} />
              </Link>
              <div className={styles.rowInfo}>
                <Link to={href} className={`${styles.rowName} ${styles.rowNameLink}`}>
                  {displayName(a)}
                </Link>
                {a.display_name && a.name && <span className={styles.rowId}>{a.name}</span>}
              </div>
              <InstagramHandleField artistId={a.id} username={a.instagram_username} />
            </div>
          )
        })}
      </div>
      {hasNextPage && <div ref={sentinel} className={styles.sentinel} />}
      {!isLoading && !error && artists.length === 0 && !hasNextPage && (
        <p className={styles.state}>아티스트가 없습니다.</p>
      )}
    </>
  )
}
