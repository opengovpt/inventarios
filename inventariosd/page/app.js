'use strict';
// inventariosd's local page: validates, summarizes, and converts AT inventory XML/CSV files locally.
// Raw file bytes are sent base64-encoded so Windows-1252 / ISO-8859-1 ERP exports never lose bytes.
// Every string inserted into the DOM goes in as plain text, never as markup.

const $ = (id) => document.getElementById(id);
const el = (tag, text, cls) => {
  const e = document.createElement(tag);
  if (text != null) e.textContent = text;
  if (cls) e.className = cls;
  return e;
};

const MAX_FILE_BYTES = 16 * 1024 * 1024;
let ended = false;
let lastFile = null; // {name, fileBase64}
let lastSummary = null;

function quoted(path) {
  if (/^[\w/.:-]+$/.test(path) || /^([A-Za-z]:\\|\\\\)[\w\\/.:-]+$/.test(path)) return path;
  if (/^[A-Za-z]:\\/.test(path) || path.startsWith('\\\\')) return '"' + path + '"';
  return "'" + path.replace(/'/g, "'\\''") + "'";
}

function bytesToBase64(bytes) {
  let binary = '';
  const chunk = 8192;
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(binary);
}

async function appPost(path, payload) {
  return fetch(path, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'X-Inventariosd-App': '1',
    },
    cache: 'no-store',
    body: JSON.stringify(payload),
  });
}

async function loadState() {
  if (ended) return;
  try {
    const r = await fetch('/app/state', {cache: 'no-store'});
    if (!r.ok) throw new Error(String(r.status));
    const st = await r.json();
    $('version').textContent = 'inventariosd ' + st.inventariosd;
    $('desktop').textContent = JSON.stringify({mcpServers: {inventarios: {command: st.program, args: ['mcp']}}}, null, 2);
    $('code').textContent = 'claude mcp add inventarios -- ' + quoted(st.program) + ' mcp';
    $('codex').textContent = 'codex mcp add inventarios -- ' + quoted(st.program) + ' mcp';
    $('offline').hidden = true;
  } catch (e) {
    $('offline').hidden = false;
  }
}

function setStatus(text, kind) {
  const box = $('status');
  if (!text) {
    box.hidden = true;
    return;
  }
  box.textContent = text;
  box.className = 'notice' + (kind ? ' ' + kind : '');
  box.hidden = false;
}

function addMetric(dl, label, value) {
  const wrap = el('div', null, 'metric');
  wrap.append(el('dt', label), el('dd', String(value)));
  dl.append(wrap);
}

function currentHeader() {
  const nif = $('csv-nif').value.trim();
  const year = parseInt($('csv-year').value, 10) || 0;
  const endDate = $('csv-enddate').value.trim();
  return {
    taxRegistrationNumber: nif,
    fiscalYear: year,
    endDate: endDate,
  };
}

function renderReport(fileName, data) {
  $('filename').textContent = fileName;
  const badge = $('badge');
  const s = data.summary || {};
  lastSummary = s;
  const errCount = data.problems ? data.problems.length : 0;

  if (data.valid) {
    const verLabel = s.fileVersion === '2_01' ? '2_01 (valorizado)' : (s.fileVersion || 'AT');
    badge.textContent = 'Válido · ' + (data.format || '').toUpperCase() + ' ' + verLabel;
    badge.className = 'badge ok';
  } else {
    badge.textContent = errCount === 1 ? '1 problema encontrado' : errCount + ' problemas encontrados';
    badge.className = 'badge bad';
  }

  const dl = $('metrics');
  dl.replaceChildren();
  addMetric(dl, 'Formato', (data.format || '—').toUpperCase());
  addMetric(dl, 'Versão AT', s.fileVersion === '2_01' ? '2_01 · Portaria 126/2019 (valorizado)' : (s.fileVersion === '1_02' ? '1_02 · Portaria 2/2015' : (s.fileVersion || '—')));
  addMetric(dl, 'NIF', s.taxRegistrationNumber || '—');
  addMetric(dl, 'Ano fiscal', s.fiscalYear || '—');
  addMetric(dl, 'Data de fim', s.endDate || '—');
  addMetric(dl, 'Sem existências', s.noStock ? 'Sim (NoStock=true)' : 'Não');
  addMetric(dl, 'Artigos', s.itemCount || 0);
  if (s.totalValue) {
    addMetric(dl, 'Valor total', s.totalValue + ' €');
  }

  const exportsRow = $('export-actions');
  exportsRow.hidden = !data.valid;
  $('dl-csv').hidden = Boolean(s.noStock);

  const catCard = $('cat-card');
  const catBody = $('cat-body');
  catBody.replaceChildren();
  if (s.byCategory && s.byCategory.length > 0) {
    for (const row of s.byCategory) {
      const tr = el('tr');
      tr.append(
        el('td', row.category, 'mono'),
        el('td', row.description || '—'),
        el('td', String(row.itemCount), 'mono'),
        el('td', row.totalValue ? row.totalValue + ' €' : '—', 'mono'),
      );
      catBody.append(tr);
    }
    catCard.hidden = false;
  } else {
    catCard.hidden = true;
  }

  const unitCard = $('unit-card');
  const unitBody = $('unit-body');
  unitBody.replaceChildren();
  if (s.byUnit && s.byUnit.length > 0) {
    for (const row of s.byUnit) {
      const tr = el('tr');
      tr.append(
        el('td', row.unitOfMeasure, 'mono'),
        el('td', String(row.itemCount), 'mono'),
        el('td', row.totalQuantity, 'mono'),
        el('td', row.totalValue ? row.totalValue + ' €' : '—', 'mono'),
      );
      unitBody.append(tr);
    }
    unitCard.hidden = false;
  } else {
    unitCard.hidden = true;
  }

  const pCard = $('problems-card');
  const pBody = $('problems-body');
  pBody.replaceChildren();
  if (data.problems && data.problems.length > 0) {
    if (data.truncated && data.problemCount > data.problems.length) {
      $('problems-title').textContent = data.problemCount + ' problemas de validação (a mostrar os primeiros ' + data.problems.length + ')';
    } else {
      $('problems-title').textContent = data.problems.length === 1
        ? '1 problema de validação'
        : data.problems.length + ' problemas de validação';
    }
    for (const p of data.problems) {
      const tr = el('tr');
      tr.append(el('td', p.field || '—', 'mono'), el('td', p.message));
      pBody.append(tr);
    }
    pCard.hidden = false;
  } else {
    pCard.hidden = true;
  }

  if (data.format === 'csv' && !data.valid && data.problems.some((p) => (p.field || '').startsWith('header.'))) {
    $('csv-options').open = true;
  }

  $('result').hidden = false;
}

async function runInspect() {
  if (!lastFile) return;
  const payload = {
    fileBase64: lastFile.fileBase64,
    format: 'auto',
    header: currentHeader(),
  };
  setStatus('A validar ' + lastFile.name + '…', '');
  try {
    const r = await appPost('/app/inventarios/inspect', payload);
    const j = await r.json().catch(() => ({}));
    if (!r.ok) {
      $('result').hidden = true;
      setStatus(j.detail || 'Não foi possível validar o ficheiro de inventário (erro ' + r.status + ').', 'bad');
      return;
    }
    setStatus('', '');
    renderReport(lastFile.name, j);
    $('recheck').hidden = false;
    $('offline').hidden = true;
  } catch (e) {
    $('result').hidden = true;
    setStatus('O inventariosd não respondeu.', 'bad');
    $('offline').hidden = false;
  }
}

async function runDownload(target) {
  if (!lastFile) return;
  setStatus('A gerar ficheiro ' + target.toUpperCase() + '…', '');
  try {
    const r = await appPost('/app/inventarios/convert', {
      fileBase64: lastFile.fileBase64,
      format: 'auto',
      header: currentHeader(),
      to: target,
    });
    const j = await r.json().catch(() => ({}));
    if (!r.ok) {
      setStatus(j.detail || 'Não foi possível converter o ficheiro (erro ' + r.status + ').', 'bad');
      return;
    }
    const nif = (lastSummary && lastSummary.taxRegistrationNumber) || 'at';
    const year = (lastSummary && lastSummary.fiscalYear) || 'inventario';
    const filename = 'inventario-' + nif + '-' + year + '.' + target;
    const mimeType = target === 'xml' ? 'application/xml;charset=utf-8' : 'text/csv;charset=utf-8';
    const blob = new Blob([j.content], {type: mimeType});
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    setStatus('Ficheiro ' + filename + ' descarregado com sucesso.', 'ok');
  } catch (e) {
    setStatus('O inventariosd não respondeu.', 'bad');
    $('offline').hidden = false;
  }
}

async function handleFile(file) {
  if (!file) return;
  if (file.size > MAX_FILE_BYTES) {
    $('result').hidden = true;
    setStatus('O ficheiro ultrapassa o limite de 16 MiB da página. Para ficheiros maiores, use «inventariosd check --max-bytes 268435456 ficheiro.xml».', 'bad');
    return;
  }
  setStatus('A ler ' + file.name + '…', '');
  try {
    const buf = await file.arrayBuffer();
    lastFile = {name: file.name, fileBase64: bytesToBase64(new Uint8Array(buf))};
    await runInspect();
  } catch (e) {
    setStatus('Não foi possível ler o ficheiro selecionado.', 'bad');
  }
}

const dropzone = $('dropzone');
const fileInput = $('file');

$('pick').addEventListener('click', (ev) => {
  ev.stopPropagation();
  fileInput.click();
});
dropzone.addEventListener('click', () => fileInput.click());
dropzone.addEventListener('dragover', (ev) => {
  ev.preventDefault();
  dropzone.classList.add('drag');
});
dropzone.addEventListener('dragleave', () => dropzone.classList.remove('drag'));
dropzone.addEventListener('drop', (ev) => {
  ev.preventDefault();
  dropzone.classList.remove('drag');
  if (ev.dataTransfer && ev.dataTransfer.files && ev.dataTransfer.files[0]) {
    handleFile(ev.dataTransfer.files[0]);
  }
});
fileInput.addEventListener('change', () => {
  if (fileInput.files && fileInput.files[0]) {
    handleFile(fileInput.files[0]);
    fileInput.value = '';
  }
});

$('recheck').addEventListener('click', () => runInspect());
$('dl-xml').addEventListener('click', () => runDownload('xml'));
$('dl-csv').addEventListener('click', () => runDownload('csv'));

$('quit').addEventListener('click', async () => {
  if (!confirm('Terminar o inventariosd? Deixa de responder a esta página e à sua IA.')) return;
  try {
    const r = await appPost('/app/quit', {});
    if (r.ok) {
      ended = true;
      $('work').hidden = true;
      $('quit').hidden = true;
      $('ended').hidden = false;
    }
  } catch (e) {
    $('offline').hidden = false;
  }
});

for (const b of document.querySelectorAll('[data-copy]')) {
  b.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText($(b.dataset.copy).textContent);
      b.textContent = 'Copiado';
      setTimeout(() => { b.textContent = 'Copiar'; }, 2000);
    } catch (e) { /* text stays selectable */ }
  });
}

loadState();
