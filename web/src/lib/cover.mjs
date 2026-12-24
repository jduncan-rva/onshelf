/** Only same-origin /api/v1/ paths and https: URLs may be rendered as cover images. */
export function isSafeCoverUrl(url) {
  if (typeof url !== 'string' || !url) return false;
  if (url.startsWith('/api/v1/')) return !url.includes('\\') && !url.split('?')[0].split('/').includes('..');
  try {
    return new URL(url).protocol === 'https:';
  } catch {
    return false;
  }
}
