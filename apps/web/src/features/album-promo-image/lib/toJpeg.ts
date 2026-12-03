// 인스타그램 Graph API는 JPEG만 받는다. 미리보기와 내려받기는 화질 손실이 없는 PNG를 그대로 쓴다.
export async function toJpeg(image: Blob): Promise<Blob> {
  const bitmap = await createImageBitmap(image)
  try {
    const canvas = document.createElement('canvas')
    canvas.width = bitmap.width
    canvas.height = bitmap.height
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('캔버스를 만들 수 없습니다')
    ctx.drawImage(bitmap, 0, 0)
    return await new Promise<Blob>((resolve, reject) =>
      canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('JPEG로 바꾸지 못했습니다'))), 'image/jpeg', 0.92),
    )
  } finally {
    bitmap.close()
  }
}
