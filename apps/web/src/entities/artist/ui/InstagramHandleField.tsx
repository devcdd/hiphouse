import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ExternalLink } from 'lucide-react'
import { updateArtistInstagram } from '@/entities/artist/api/artistApi'
import styles from './InstagramHandleField.module.css'

// 서버 normalizeInstagramUsername과 같은 규칙으로 미리 다듬어, 저장 전에도 열어 볼 주소를 만든다.
function handleOf(raw: string): string {
  const s = raw.trim().toLowerCase()
  const fromUrl = s.includes('instagram.com/') ? s.slice(s.indexOf('instagram.com/') + 'instagram.com/'.length) : s
  return fromUrl.split(/[/?#]/)[0].replace(/^@/, '')
}

// 관리자 전용 인스타그램 아이디 입력칸. 계정을 잘못 적으면 엉뚱한 사람이 태그되므로,
// 저장하기 전에 프로필을 새 탭으로 열어 본인 계정인지 확인할 수 있게 한다.
export function InstagramHandleField({
  artistId,
  username,
  onSaved,
}: {
  artistId: string
  username: string | null
  onSaved?: (username: string | null) => void
}) {
  const qc = useQueryClient()
  const [text, setText] = useState(username ?? '')
  // 목록이 다시 불려 저장된 값이 바뀌면 입력칸도 따라간다.
  useEffect(() => setText(username ?? ''), [username])
  const handle = handleOf(text)

  const save = useMutation({
    mutationFn: () => updateArtistInstagram(artistId, text),
    onSuccess: (res) => {
      setText(res.instagram_username ?? '')
      onSaved?.(res.instagram_username)
      qc.invalidateQueries({ queryKey: ['artist', artistId] })
      qc.invalidateQueries({ queryKey: ['artists'] })
      // 앨범 응답의 크레딧에도 아이디가 실려서 게시 창이 그 값을 읽는다.
      qc.invalidateQueries({ queryKey: ['albums'] })
      qc.invalidateQueries({ queryKey: ['album'] })
    },
  })

  return (
    <form
      className={styles.form}
      onSubmit={(e) => {
        e.preventDefault()
        save.mutate()
      }}
    >
      <label className={styles.field}>
        <span className={styles.at} aria-hidden>
          @
        </span>
        <input
          className={styles.input}
          value={text}
          onChange={(e) => setText(e.target.value)}
          placeholder="인스타그램 아이디"
          aria-label="인스타그램 아이디"
          title="@아이디나 프로필 주소를 붙여 넣어도 됩니다. 비우고 저장하면 지워집니다"
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
        />
      </label>
      {handle && (
        <a
          className={styles.open}
          href={`https://www.instagram.com/${encodeURIComponent(handle)}/`}
          target="_blank"
          rel="noreferrer"
          title={`@${handle} 프로필을 새 탭에서 확인`}
        >
          <ExternalLink size={14} strokeWidth={2.2} />
          확인
        </a>
      )}
      <button type="submit" className={styles.save} disabled={save.isPending || handle === (username ?? '')}>
        {save.isPending ? '저장 중…' : '저장'}
      </button>
      {save.isError && <span className={styles.error}>{save.error.message}</span>}
    </form>
  )
}
