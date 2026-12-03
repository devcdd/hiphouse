export type { Artist } from './model/types'
export { useArtist } from './api/useArtist'
export { useArtistSearch } from './api/useArtistSearch'
export {
  fetchArtists,
  updateArtistAliases,
  updateArtistDisplayName,
  updateArtistReleasesWatch,
  updateArtistInstagram,
  deleteArtist,
  mergeArtists,
} from './api/artistApi'
export type { DeleteMode } from './api/artistApi'
export { ArtistCard } from './ui/ArtistCard'
export { ArtistCardSkeleton } from './ui/ArtistCardSkeleton'
export { ArtistCombobox } from './ui/ArtistCombobox'
export { InstagramHandleField } from './ui/InstagramHandleField'
