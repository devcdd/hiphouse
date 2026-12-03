import { MessageSquareText } from 'lucide-react'
import type { Album } from '@/entities/album'
import { useToast } from '@/shared/ui/toast'
import { announcementText } from '../lib/announcement'
import styles from './PromoImageButton.module.css'

export function CopyAnnouncementButton({ album }: { album: Album }) {
  const toast = useToast()

  const onClick = async () => {
    try {
      await navigator.clipboard.writeText(announcementText(album))
      toast('홍보 멘트를 복사했습니다')
    } catch {
      toast('홍보 멘트를 복사하지 못했습니다', 'error')
    }
  }

  return (
    <button
      type="button"
      className={styles.btn}
      onClick={onClick}
      aria-label="홍보 멘트 복사"
      title="홍보 멘트 복사"
    >
      <MessageSquareText size={16} strokeWidth={2.2} />
    </button>
  )
}
