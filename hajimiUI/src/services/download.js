// Shared browser download triggers for Blob and plain-text/JSON exports.
export function triggerBlobDownload(blob, filename) {
  const blobUrl = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = blobUrl
  anchor.download = filename
  document.body.appendChild(anchor)
  anchor.click()
  document.body.removeChild(anchor)
  URL.revokeObjectURL(blobUrl)
}

export function downloadTextFile(content, filename, mimeType = 'text/plain;charset=utf-8') {
  triggerBlobDownload(new Blob([content], { type: mimeType }), filename)
}
