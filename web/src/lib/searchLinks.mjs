export function validateSearchLink(link) {
  const errors = { label: '', url_template: '' };
  if (!link.label.trim()) errors.label = 'Enter a label.';
  const template = link.url_template.trim();
  try {
    if (!/^https?:\/\/[^\/?#\s]+/i.test(template) || /%(?![0-9a-f]{2})/i.test(template)) throw new Error();
    const url = new URL(template.replace(/\{(?:query|title|author|isbn)\}/g, 'value'));
    if (!/^https?:$/.test(url.protocol) || !url.hostname) throw new Error();
  } catch {
    errors.url_template = 'Enter an absolute HTTP or HTTPS URL.';
  }
  return errors;
}

export function expandSearchLinks(links, { title = '', author = '', isbn = '', query = '' } = {}) {
  const values = { title, author, isbn, query: title ? [title, author].filter(Boolean).join(' ') : query };
  return links.flatMap((link) => {
    const placeholders = [...link.url_template.matchAll(/\{(query|title|author|isbn)\}/g)].map((match) => match[1]);
    if (!isbn && placeholders.length && placeholders.every((name) => name === 'isbn')) return [];
    if (validateSearchLink(link).url_template) return [];
    return [{ label: link.label, url: link.url_template.replace(/\{(query|title|author|isbn)\}/g, (_, name) => encodeURIComponent(values[name])) }];
  });
}

export function scanSearchLinkInput(result) {
  if (!result) return { title: '', author: '', isbn: '', query: '' };
  const query = String(result.query ?? '').trim();
  if (result.work) {
    return {
      title: String(result.work.title ?? '').trim(),
      author: String(result.work.authors?.[0]?.name ?? '').trim(),
      isbn: String(result.work.primary_isbn ?? '').trim(),
      query
    };
  }
  if (result.candidate) {
    return {
      title: String(result.candidate.title ?? '').trim(),
      author: String(result.candidate.authors?.[0] ?? '').trim(),
      isbn: String(result.candidate.isbn13 ?? result.candidate.isbn10 ?? '').trim(),
      query
    };
  }
  return { title: '', author: '', isbn: '', query };
}

export function showScanSearchLinks({ cachedOnly, view, result }) {
  return Boolean(!cachedOnly && view === 'result' && result && !result.work?.owned && (result.work || result.candidate));
}
