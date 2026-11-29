const search = document.querySelector('#search');
const category = document.querySelector('#category');
const catalog = document.querySelector('#catalog');
const status = document.querySelector('#status');

function element(tag, text, className) {
  const result = document.createElement(tag);
  if (text) result.textContent = text;
  if (className) result.className = className;
  return result;
}

function card(entry) {
  const article = element('article', '', 'card');
  const actions = element('div', '', 'actions');
  const download = element('a', 'Download package', 'download');
  download.href = entry.archive;
  download.download = '';
  download.setAttribute('aria-label', `Download ${entry.name}`);
  const source = element('a', 'Source');
  source.href = entry.source;
  actions.append(download, source);
  const integrity = element('details');
  integrity.append(element('summary', 'SHA-256 checksum'), element('code', entry.sha256));
  article.append(element('p', `${entry.category} · v${entry.version}`, 'metadata'), element('h2', entry.name), element('p', entry.description), actions, integrity);
  return article;
}

try {
  const response = await fetch(new URL('./catalog.json', import.meta.url));
  if (!response.ok) throw new Error('Catalog unavailable');
  const { entries } = await response.json();
  const categories = [...new Set(entries.map((entry) => entry.category))].sort((a, b) => a.localeCompare(b));
  for (const label of categories) category.add(new Option(label, label));

  function render() {
    const term = search.value.trim().toLowerCase();
    const matches = entries.filter(
      (entry) => (!category.value || entry.category === category.value) && [entry.name, entry.description, entry.category].some((value) => value.toLowerCase().includes(term))
    );
    catalog.replaceChildren(...matches.map(card));
    status.textContent = matches.length === 0 ? 'No extensions match your search.' : `${matches.length} ${matches.length === 1 ? 'extension' : 'extensions'}`;
  }

  search.addEventListener('input', render);
  category.addEventListener('change', render);
  render();
} catch {
  status.textContent = 'The catalog could not be loaded. Refresh the page to retry.';
}
