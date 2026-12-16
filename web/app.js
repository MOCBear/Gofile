import { AppearanceManager } from './appearance.js';
import { SettingsManager } from './settings.js';
import { DatabaseWorkspace } from './database.js';

const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => [...root.querySelectorAll(selector)];

const state = {
  source: 'local', sourceName: '本地文件', sourceProtocol: 'local', sourceSecurity: '', path: '', startPath: '', entries: [], selected: new Set(),
  sort: 'name', descending: false, view: localStorage.getItem('gofile-view') || 'list',
  query: '', remotes: [], tasks: [], uploads: [], loading: false, mapZoom: 1,
  clipboard: null, previewEntry: null, previewURL: '', iso: null, nextCursor: '', downloadRequests: {}, downloadSubscriptions: {},
};

const fileInput = $('#fileInput');
const modal = $('#modal');
const previewDialog = $('#previewDialog');
const imageEditor = $('#imageEditor');
let modalResolve = null;
let modalSequence = 0;
let modalClosedSequence = 0;
let dragDepth = 0;
let searchTimer = null;
let editor = null;
let globalController = null;
let globalSequence = 0;
let globalResults = [];
let globalIndex = 0;
let globalTimer = null;

function icon(name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
  use.setAttribute('href', `#i-${name}`);
  svg.append(use);
  return svg;
}

function node(tag, options = {}, children = []) {
  const element = document.createElement(tag);
  for (const [key, value] of Object.entries(options)) {
    if (key === 'class') element.className = value;
    else if (key === 'text') element.textContent = value;
    else if (key.startsWith('on')) element.addEventListener(key.slice(2), value);
    else if (value !== undefined && value !== null) element.setAttribute(key, value);
  }
  for (const child of children) element.append(child);
  return element;
}

function closeModal() {
  modalClosedSequence = modalSequence;
  modal.close();
}

function onCurrentModalClose(sequence, callback) {
  const handler = () => {
    if (modalClosedSequence !== sequence) return;
    modal.removeEventListener('close', handler);
    callback();
  };
  modal.addEventListener('close', handler);
}

function authHeaders() {
  const token = sessionStorage.getItem('gofile-token');
  return { 'X-GoFile-Request': '1', ...(token ? { Authorization: `Bearer ${token}` } : {}) };
}

function friendlyError(message) {
  if (/read.only file system|\berofs\b/i.test(message)) return '当前位置被 macOS 挂载为只读（通常是系统根目录或受保护卷）。请转到用户目录，或选择其他可写磁盘。';
  if (/operation not permitted|permission denied|\beacces\b|\beperm\b/i.test(message)) return '操作系统拒绝了访问。请检查目录权限，或授予 GoFile 相应的文件/完全磁盘访问权限。';
  return message;
}

async function authenticatedFetch(url, options = {}) {
  const headers = { ...authHeaders(), ...(options.headers || {}) };
  const response = await fetch(url, { ...options, headers });
  if (response.status === 401 && !options.authRetried) {
    const token = await requestToken();
    if (token) {
      sessionStorage.setItem('gofile-token', token);
      return authenticatedFetch(url, { ...options, authRetried: true });
    }
  }
  return response;
}

async function api(url, options = {}) {
  const request = { ...options };
  if (request.json !== undefined) {
    request.headers = { ...(request.headers || {}), 'Content-Type': 'application/json' };
    request.body = JSON.stringify(request.json);
    delete request.json;
  }
  const response = await authenticatedFetch(url, request);
  if (!response.ok) {
    let message = `请求失败 (${response.status})`;
    try { message = (await response.json()).error || message; } catch {}
    throw new Error(friendlyError(message));
  }
  if (response.status === 204) return null;
  if (!response.headers.get('content-type')?.includes('application/json')) return null;
  return response.json();
}

async function apiBlob(url, options = {}) {
  const response = await authenticatedFetch(url, options);
  if (!response.ok) {
    let message = '文件读取失败';
    try { message = (await response.json()).error || message; } catch {}
    throw new Error(friendlyError(message));
  }
  return response.blob();
}

let tokenPrompt = null;
function requestToken() {
  if (tokenPrompt) return tokenPrompt;
  tokenPrompt = new Promise(resolve => {
    const wrapper = node('div');
    const field = node('label', { class: 'field', text: '访问令牌' });
    const input = node('input', { type: 'password', required: 'required', autocomplete: 'current-password' });
    field.append(input);
    wrapper.append(field, node('p', { class: 'field-hint', text: '请输入 GOFILE_TOKEN、令牌文件或 -token 启动参数中的访问令牌。' }));
    openModal({ title: '需要访问令牌', body: wrapper, confirmText: '验证', onConfirm: () => {
      if (!input.value) return false;
      resolve(input.value);
      return true;
    } });
    onCurrentModalClose(modalSequence, () => { tokenPrompt = null; resolve(null); });
  });
  return tokenPrompt;
}

function toast(message, type = 'info', duration = 3500) {
  const item = node('div', { class: `toast ${type}`, text: message });
  $('#toastStack').append(item);
  setTimeout(() => item.remove(), duration);
}

function formatSize(size, directory = false) {
  if (directory) return '—';
  if (!Number.isFinite(size) || size < 0) return '—';
  if (size < 1024) return `${size} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = size / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
  return `${value >= 100 ? value.toFixed(0) : value.toFixed(1)} ${units[unit]}`;
}

function formatTime(value) {
  if (!value || value.startsWith('0001-')) return '—';
  const date = new Date(value);
  const now = new Date();
  const sameDay = date.toDateString() === now.toDateString();
  return new Intl.DateTimeFormat('zh-CN', sameDay ? { hour: '2-digit', minute: '2-digit' } : { year: 'numeric', month: '2-digit', day: '2-digit' }).format(date);
}

function joinPath(base, name) {
  const parts = [...base.split('/'), ...name.split('/')].filter(Boolean);
  return parts.join('/');
}

function parentPath(value) {
  return value.split('/').filter(Boolean).slice(0, -1).join('/');
}

function baseName(value) { return value.split('/').filter(Boolean).pop() || ''; }

function extension(entry) { return baseName(entry.name).split('.').pop().toLowerCase(); }

function kindOf(entry) {
  if (entry.directory) return 'directory';
  const ext = extension(entry);
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'avif', 'svg'].includes(ext) || entry.mime?.startsWith('image/')) return 'image';
  if (['mp3', 'wav', 'ogg', 'flac', 'm4a', 'aac'].includes(ext) || entry.mime?.startsWith('audio/')) return 'audio';
  if (['mp4', 'webm', 'mov', 'mkv', 'avi', 'm4v'].includes(ext) || entry.mime?.startsWith('video/')) return 'video';
  if (['zip', '7z', 'rar', 'tar', 'gz', 'tgz', 'bz2', 'xz'].includes(ext)) return 'archive';
  if (['go', 'js', 'ts', 'json', 'css', 'html', 'xml', 'py', 'java', 'c', 'cpp', 'h', 'rs', 'sh', 'sql', 'yaml', 'yml', 'toml'].includes(ext)) return 'code';
  if (['txt', 'md', 'log', 'csv', 'ini', 'conf'].includes(ext) || entry.mime?.startsWith('text/')) return 'text';
  return 'file';
}

function kindLabel(kind) {
  return ({ directory: '文件夹', image: '图片', audio: '音频', video: '视频', archive: '压缩包', code: '代码', text: '文本', file: '文件' })[kind] || '文件';
}

function iconFor(entry) {
  const kind = kindOf(entry);
  return ({ directory: 'folder', image: 'image', code: 'code', archive: 'archive', text: 'file' })[kind] || 'file';
}

function isRemote() { return state.source !== 'local'; }
function isMySQL() { return state.sourceProtocol === 'mysql'; }

function endpoint(path) {
  if (!isRemote()) return path;
  return path.replace('/api/', '/api/remote/');
}

async function loadDirectory(path = state.path, quiet = false, appendPage = false) {
  state.loading = true;
  if (!quiet) $('#loadingState').classList.remove('hidden');
  try {
    let result;
    if (isRemote()) {
      result = await api(`/api/remote/list?${new URLSearchParams({ id: state.source, path })}`);
    } else {
      result = await api(`/api/list?${new URLSearchParams({ path, limit: 500, ...(appendPage ? { cursor: state.nextCursor } : {}) })}`);
    }
    state.path = path;
    state.entries = appendPage ? [...state.entries, ...(result.entries || [])] : (result.entries || []);
    state.nextCursor = isRemote() ? '' : (result.nextCursor || '');
    if (!appendPage) {
      state.selected.clear();
      state.query = '';
      $('#searchInput').value = '';
      $('#clearSearch').classList.add('hidden');
    }
    render();
  } catch (error) {
    toast(error.message, 'error', 6000);
  } finally {
    state.loading = false;
    $('#loadingState').classList.add('hidden');
  }
}

function navigate(path) {
  closeMenus();
  loadDirectory(path);
  closeSidebar();
}

async function search(value) {
  state.query = value.trim();
  $('#clearSearch').classList.toggle('hidden', !state.query);
  if (!state.query) {
    render();
    return;
  }
  if (isRemote()) {
    render();
    return;
  }
  try {
    $('#loadingState').classList.remove('hidden');
    const result = await api(`/api/search?${new URLSearchParams({ path: state.path, q: state.query, limit: 300 })}`);
    if (state.query !== value.trim()) return;
    state.entries = result.entries || [];
    state.selected.clear();
    render();
  } catch (error) { toast(error.message, 'error'); }
  finally { $('#loadingState').classList.add('hidden'); }
}

function openGlobalSearch() {
  const dialog = $('#globalSearchDialog');
  if (!dialog.open) dialog.showModal();
  const input = $('#globalSearchInput');
  input.focus(); input.select();
  renderGlobalResults();
}

function closeGlobalSearch() {
  globalController?.abort();
  if ($('#globalSearchDialog').open) $('#globalSearchDialog').close();
}

function renderGlobalResults() {
  const list = $('#globalSearchResults');
  list.replaceChildren();
  globalIndex = Math.max(0, Math.min(globalIndex, globalResults.length - 1));
  globalResults.forEach((entry, index) => {
    const button = node('button', { class: `global-result ${index === globalIndex ? 'active' : ''}`, role: 'option', 'aria-selected': String(index === globalIndex) });
    const fileIcon = node('span', { class: `file-icon ${kindOf(entry)}` }); fileIcon.append(icon(iconFor(entry)));
    const copy = node('span', { class: 'global-result-copy' });
    copy.append(node('span', { class: 'global-result-name', text: entry.name }), node('span', { class: 'global-result-path', text: entry.path }));
    button.append(fileIcon, copy);
    button.addEventListener('click', () => openGlobalResult(entry));
    list.append(button);
  });
}

async function openGlobalResult(entry) {
  closeGlobalSearch();
  database.close();
  state.source = 'local'; state.sourceName = '本地文件'; state.sourceProtocol = 'local'; state.sourceSecurity = '';
  $('#localLocation').classList.add('active'); renderRemotes();
  if (entry.directory) { navigate(entry.path); return; }
  await loadDirectory(parentPath(entry.path));
  await showPreview(entry);
}

async function runGlobalSearch(value) {
  const query = value.trim();
  globalController?.abort();
  const sequence = ++globalSequence;
  globalResults = []; globalIndex = 0;
  renderGlobalResults();
  if (!query) { $('#globalSearchStatus').textContent = '输入文件名或路径片段，支持乱序子序列匹配'; return; }
  const controller = new AbortController();
  globalController = controller;
  $('#globalSearchStatus').textContent = '正在全局查找…';
  try {
    const response = await authenticatedFetch(`/api/search/global?${new URLSearchParams({ q: query, limit: 100 })}`, { signal: controller.signal });
    if (!response.ok) {
      let message = `全局查找失败 (${response.status})`;
      try { message = (await response.json()).error || message; } catch {}
      throw new Error(message);
    }
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    const consume = line => {
      if (!line.trim()) return;
      const batch = JSON.parse(line);
      if (sequence !== globalSequence) return;
      if (batch.error) throw new Error(batch.error);
      globalResults = batch.entries || [];
      renderGlobalResults();
      $('#globalSearchStatus').textContent = batch.complete ? `找到 ${globalResults.length} 条最佳结果` : `已加载 ${globalResults.length} 条，继续搜索…`;
      if (batch.complete) $('#globalSearchStatus').textContent = `搜索完成 · ${globalResults.length} 条最佳结果`;
    };
    while (true) {
      const { done, value: chunk } = await reader.read();
      buffer += decoder.decode(chunk || new Uint8Array(), { stream: !done });
      const lines = buffer.split('\n');
      buffer = lines.pop() || '';
      for (const line of lines) consume(line);
      if (done) break;
    }
    if (buffer.trim()) consume(buffer);
    if (sequence === globalSequence && $('#globalSearchStatus').textContent.includes('继续搜索')) {
      $('#globalSearchStatus').textContent = `已显示 ${globalResults.length} 条部分结果；可缩小关键词继续查找`;
    }
  } catch (error) {
    if (error.name !== 'AbortError' && sequence === globalSequence) {
      $('#globalSearchStatus').textContent = error.message;
    }
  }
}

function visibleEntries() {
  let entries = [...state.entries];
  if (state.query && isRemote()) entries = entries.filter(entry => entry.name.toLowerCase().includes(state.query.toLowerCase()));
  entries.sort((a, b) => {
    if (a.directory !== b.directory) return a.directory ? -1 : 1;
    let result;
    if (state.sort === 'size') result = a.size - b.size;
    else if (state.sort === 'time') result = new Date(a.modTime) - new Date(b.modTime);
    else result = a.name.localeCompare(b.name, 'zh-CN', { numeric: true, sensitivity: 'base' });
    return state.descending ? -result : result;
  });
  return entries;
}

function render() {
  $('#locationTitle').textContent = state.query ? `搜索“${state.query}”` : (baseName(state.path) || state.sourceName);
  $('#locationEyebrow').textContent = isRemote() ? `${state.sourceName.toUpperCase()} · REMOTE` : 'LOCAL WORKSPACE';
  $('#locationDescription').textContent = state.query ? '在当前目录及其子目录中查找' : (isRemote() ? state.sourceSecurity : '安全、快速地管理你的文件与目录');
  const entries = visibleEntries();
  $('#itemCount').textContent = `${entries.length} 项`;
  $('#statusText').textContent = `${state.sourceName} · ${state.path || '/'}`;
  renderBreadcrumbs();
  renderRows(entries);
  renderSelection();
  renderMap(entries);
  $$('.sort-button').forEach(button => {
    button.classList.toggle('active', button.dataset.sort === state.sort);
    button.classList.toggle('desc', button.dataset.sort === state.sort && state.descending);
  });
  $('#listView').classList.toggle('hidden', state.view !== 'list');
  $('#mapView').classList.toggle('hidden', state.view !== 'map');
  $('#listViewButton').classList.toggle('active', state.view === 'list');
  $('#mapViewButton').classList.toggle('active', state.view === 'map');
  $('#loadMore').classList.toggle('hidden', isRemote() || !state.nextCursor || !!state.query);
  $('#remoteDownloadButton').disabled = isRemote();
  $('#newButton').disabled = isMySQL();
  $('#copyButton').disabled = !state.selected.size || isRemote();
  $('#moveButton').disabled = !state.selected.size || isRemote();
  $('#archiveButton').disabled = !state.selected.size || isRemote();
}

function renderBreadcrumbs() {
  const nav = $('#breadcrumbs');
  nav.replaceChildren();
  const root = node('button', { class: `breadcrumb ${!state.path ? 'current' : ''}`, onclick: () => navigate('') });
  root.append(icon(isRemote() ? 'cloud' : 'home'), document.createTextNode(state.sourceName));
  root.style.display = 'inline-flex'; root.style.alignItems = 'center'; root.style.gap = '5px';
  nav.append(root);
  const parts = state.path.split('/').filter(Boolean);
  parts.forEach((part, index) => {
    nav.append(icon('chevron'));
    nav.append(node('button', { class: `breadcrumb ${index === parts.length - 1 ? 'current' : ''}`, text: part, onclick: () => navigate(parts.slice(0, index + 1).join('/')) }));
  });
  if (state.query) {
    nav.append(icon('chevron'), node('span', { class: 'breadcrumb current', text: `搜索：${state.query}` }));
  }
}

function renderRows(entries) {
  const container = $('#fileRows');
  container.replaceChildren();
  $('#emptyState').classList.toggle('hidden', entries.length !== 0);
  $('.file-table').classList.toggle('hidden', entries.length === 0);
  for (const entry of entries) {
    const kind = kindOf(entry);
    const row = node('div', { class: `file-row ${state.selected.has(entry.path) ? 'selected' : ''}`, role: 'row', tabindex: '0' });
    row.dataset.path = entry.path;
    const check = node('div', { class: 'check-cell' });
    const label = node('label', { class: 'checkbox' });
    const input = node('input', { type: 'checkbox', 'aria-label': `选择 ${entry.name}` });
    input.checked = state.selected.has(entry.path);
    input.addEventListener('change', event => { event.stopPropagation(); toggleSelection(entry.path, input.checked); });
    label.append(input, node('span')); check.append(label);
    const name = node('div', { class: 'name-cell', title: entry.name });
    const fileIcon = node('span', { class: `file-icon ${kind}` }); fileIcon.append(icon(iconFor(entry)));
    const textWrap = node('div', { class: 'file-label' });
    textWrap.append(node('span', { class: 'file-name', text: entry.name }), node('span', { class: 'file-subtitle', text: `${kindLabel(kind)}${entry.symlink ? ' · 符号链接' : ''}` }));
    name.append(fileIcon, textWrap);
    name.addEventListener('dblclick', () => openEntry(entry));
    name.addEventListener('click', event => {
      if (event.detail === 1 && window.matchMedia('(pointer: coarse)').matches) openEntry(entry);
    });
    const size = node('div', { class: 'size-cell', text: formatSize(entry.size, entry.directory) });
    const time = node('div', { class: 'time-cell', text: formatTime(entry.modTime) });
    const actions = node('div', { class: 'row-actions' });
    const more = node('button', { class: 'icon-btn', 'aria-label': `${entry.name} 的更多操作` }); more.append(icon('more'));
    more.addEventListener('click', event => { event.stopPropagation(); showEntryMenu(entry, event.clientX, event.clientY); });
    actions.append(more);
    row.append(check, name, size, time, actions);
    row.addEventListener('click', event => {
      if (event.target.closest('button,input,label')) return;
      if (event.ctrlKey || event.metaKey) toggleSelection(entry.path);
      else selectOnly(entry.path);
    });
    row.addEventListener('dblclick', event => { if (!event.target.closest('button,input,label')) openEntry(entry); });
    row.addEventListener('keydown', event => { if (event.key === 'Enter') openEntry(entry); });
    row.addEventListener('contextmenu', event => { event.preventDefault(); if (!state.selected.has(entry.path)) selectOnly(entry.path); showEntryMenu(entry, event.clientX, event.clientY); });
    container.append(row);
  }
}

function selectOnly(path) {
  if (state.selected.size === 1 && state.selected.has(path)) return;
  state.selected = new Set([path]);
  renderSelection();
}

function toggleSelection(path, force) {
  const selected = force === undefined ? !state.selected.has(path) : force;
  if (selected) state.selected.add(path); else state.selected.delete(path);
  renderSelection();
}

function selectedEntries() { return state.entries.filter(entry => state.selected.has(entry.path)); }

function renderSelection() {
  for (const row of $$('.file-row[data-path]')) {
    const selected = state.selected.has(row.dataset.path);
    row.classList.toggle('selected', selected);
    const input = $('input[type="checkbox"]', row);
    if (input) input.checked = selected;
  }
  const count = state.selected.size;
  $$('.requires-selection').forEach(button => { button.disabled = count === 0; });
  $('#copyButton').disabled = count === 0 || isRemote();
  $('#moveButton').disabled = count === 0 || isRemote();
  $('#archiveButton').disabled = count === 0 || isRemote();
  $('#selectionText').textContent = count ? `已选择 ${count} 项` : '拖放文件到此窗口即可上传';
  const all = visibleEntries();
  $('#selectAll').checked = all.length > 0 && all.every(entry => state.selected.has(entry.path));
  $('#selectAll').indeterminate = count > 0 && !$('#selectAll').checked;
}

function openModal({ title, eyebrow = 'FILE OPERATION', body, confirmText = '确定', danger = false, onConfirm }) {
  if (modal.open) closeModal();
  modalSequence++;
  $('#modalTitle').textContent = title;
  $('#modalEyebrow').textContent = eyebrow;
  const bodyElement = $('#modalBody');
  bodyElement.replaceChildren();
  if (typeof body === 'string') bodyElement.append(node('p', { class: 'modal-description', text: body }));
  else if (body) bodyElement.append(body);
  const confirm = $('#modalConfirm');
  confirm.textContent = confirmText;
  confirm.className = `button ${danger ? 'primary danger-text' : 'primary'}`;
  modalResolve = onConfirm;
  modal.showModal();
  setTimeout(() => [...bodyElement.querySelectorAll('input:not([type="radio"]),select')].find(element => !element.closest('.hidden'))?.focus(), 50);
}

$('#modalForm').addEventListener('submit', async event => {
  event.preventDefault();
  if (event.submitter?.value === 'cancel') { closeModal(); return; }
  if (!modalResolve) { closeModal(); return; }
  const confirm = $('#modalConfirm');
  confirm.disabled = true;
  try {
    const result = await modalResolve();
    if (result !== false && modal.open) closeModal();
  } catch (error) { toast(error.message, 'error', 6000); }
  finally { confirm.disabled = false; }
});

function promptValue(title, label, value = '', hint = '', { allowEmpty = false } = {}) {
  return new Promise(resolve => {
    const wrapper = node('div');
    const field = node('label', { class: 'field', text: label });
    const input = node('input', { value });
    input.required = !allowEmpty;
    input.value = value;
    field.append(input); wrapper.append(field);
    if (hint) wrapper.append(node('p', { class: 'field-hint', text: hint }));
    let result = null;
    openModal({ title, body: wrapper, onConfirm: () => {
      const candidate = input.value.trim();
      if (!allowEmpty && !candidate) return false;
      result = candidate;
      return true;
    } });
    onCurrentModalClose(modalSequence, () => resolve(result));
  });
}

function confirmAction(title, message, confirmText = '确定', danger = false) {
  return new Promise(resolve => {
    const content = node('div');
    if (danger) content.append(node('div', { class: 'warning-box', text: '此操作会立即生效，请确认你已选择正确的项目。' }));
    content.append(node('p', { class: 'modal-description', text: message }));
    openModal({ title, body: content, confirmText, danger, onConfirm: () => { resolve(true); return true; } });
    onCurrentModalClose(modalSequence, () => resolve(false));
  });
}

function confirmFileMutation(kind, count, destination) {
  const always = kind === 'move' || kind === 'extract';
  if (!always && count < 2) return Promise.resolve(true);
  const details = {
    copy: ['确认批量复制', `将复制 ${count} 项到“${destination || '/'}”。`, '复制'],
    move: ['确认移动', `将移动 ${count} 项到“${destination || '/'}”，原位置的项目将不再保留。`, '移动'],
    compress: ['确认批量压缩', `将把 ${count} 项压缩到“${destination}”。`, '开始压缩'],
    extract: ['确认解压', `将解压归档并写入新目录“${destination}”。请确认目标位置和可用磁盘空间。`, '开始解压'],
    upload: ['确认批量上传', `将上传 ${count} 个文件到“${destination || '/'}”。`, '上传'],
  }[kind];
  return confirmAction(details[0], details[1], details[2], kind === 'move' || kind === 'extract');
}

async function showNewDialog() {
  if (isMySQL()) { toast('MySQL 工作区请使用“新建查询”', 'info'); return; }
  const wrapper = node('div');
  const choices = node('div', { class: 'choice-list' });
  const nameField = node('label', { class: 'field', text: '名称' });
  const input = node('input', { required: 'required', placeholder: '输入名称' });
  nameField.append(input);
  for (const [value, title, subtitle] of [['folder', '新建文件夹', '整理你的文件'], ['file', '新建空白文件', '例如 README.md']]) {
    const label = node('label', { class: 'field choice' });
    const radio = node('input', { type: 'radio', name: 'newType', value });
    radio.checked = value === 'folder';
    label.append(radio, node('strong', { text: title }), node('small', { text: subtitle }));
    choices.append(label);
  }
  wrapper.append(choices, node('div', { style: 'height:16px' }), nameField);
  openModal({ title: '新建项目', body: wrapper, confirmText: '创建', onConfirm: async () => {
    if (!input.value.trim()) return false;
    if (/[/\\\0]/.test(input.value)) { toast('名称不能包含斜杠', 'error'); return false; }
    const type = $('input[name="newType"]:checked', wrapper).value;
    await operation(type === 'folder' ? 'mkdir' : 'create', { path: joinPath(state.path, input.value.trim()) });
    toast(type === 'folder' ? '文件夹已创建' : '文件已创建', 'success');
    await loadDirectory(state.path, true);
    return true;
  } });
}

async function showRemoteDownloadDialog(preset = {}) {
  if (isRemote()) { toast('远程下载保存到本地工作区，请先切换到本地文件', 'info'); return; }
  try {
    const subscriptions = await api('/api/downloads/subscriptions');
    state.downloadSubscriptions = {};
    for (const subscription of subscriptions || []) state.downloadSubscriptions[subscription.id] = subscription;
  } catch {}
  const wrapper = node('div');
  const choices = node('div', { class: 'choice-list' });
  const urlField = node('label', { class: 'field' });
  const urlLabel = node('span', { text: '文件下载链接' });
  const urlInput = node('input', { type: 'text', required: 'required', autocomplete: 'off', placeholder: 'https://example.com/file.zip' });
  urlField.append(urlLabel, urlInput);
  const nameField = node('label', { class: 'field' });
  const nameInput = node('input', { placeholder: '留空从响应或链接中识别' });
  nameField.append(node('span', { text: '保存文件名（可选）' }), nameInput);
  const destinationField = node('label', { class: 'field' });
  const destinationInput = node('input', { value: preset.destination ?? state.path, placeholder: '留空保存到本地管理根目录' });
  destinationField.append(node('span', { text: '保存目录（相对于本地管理根目录）' }), destinationInput);
  const segmentsField = node('label', { class: 'field' });
  const segmentsInput = node('select');
  for (const [value, text] of [['', '自动（推荐）'], ['1', '1 连接'], ['2', '2 连接'], ['4', '4 连接'], ['8', '8 连接']]) {
    segmentsInput.append(node('option', { value, text }));
  }
  segmentsInput.value = preset.segments == null ? '' : String(preset.segments);
  segmentsField.append(node('span', { text: '并行分片' }), segmentsInput);
  const networkField = node('label', { class: 'field' });
  const networkInput = node('select');
  for (const [value, text] of [['direct', '直连'], ['manual', '手动代理'], ['subscription', '订阅节点']]) networkInput.append(node('option', { value, text }));
  networkInput.value = preset.network?.mode || 'direct';
  networkField.append(node('span', { text: '网络连接（仅当前任务）' }), networkInput);
  const manualField = node('label', { class: 'field' });
  const manualInput = node('input', { autocomplete: 'off', placeholder: 'socks5://127.0.0.1:1080 或 http://127.0.0.1:8080' });
  manualInput.value = preset.network?.proxyUrl || '';
  manualField.append(node('span', { text: '代理地址（可包含账号密码）' }), manualInput);
  const subscriptionField = node('div', { class: 'field' });
  const subscriptionInput = node('input', { type: 'url', autocomplete: 'off', placeholder: 'https://example.com/subscription' });
  const importButton = node('button', { type: 'button', class: 'button secondary compact', text: '导入订阅' });
  const removeSubscriptionButton = node('button', { type: 'button', class: 'button ghost compact hidden', text: '移除订阅' });
  const subscriptionRow = node('div', { class: 'toolbar-group' });
  subscriptionRow.append(subscriptionInput, importButton, removeSubscriptionButton);
  const nodeSelect = node('select');
  const subscriptionStatus = node('small', { class: 'field-hint', text: '支持 Base64 列表和 Clash/Mihomo YAML；优先保存到钥匙串，失败时仅本次运行保留' });
  subscriptionField.append(node('span', { text: '订阅链接' }), subscriptionRow, nodeSelect, subscriptionStatus);
  const hint = node('p', { class: 'field-hint' });
  const renderNodes = preferred => {
    nodeSelect.replaceChildren();
    for (const subscription of Object.values(state.downloadSubscriptions)) {
      for (const item of subscription.nodes) {
        const option = node('option', { value: `${subscription.id}:${item.id}`, text: `${item.name} · ${item.type.toUpperCase()}${item.requiresCore ? ' · 需完整核心' : ''}` });
        option.disabled = !item.supported || (item.requiresCore && !settingsManager.values.fullSubscriptionCore);
        nodeSelect.append(option);
      }
    }
    nodeSelect.value = preferred || nodeSelect.value;
    if (nodeSelect.selectedIndex < 0) nodeSelect.selectedIndex = 0;
    removeSubscriptionButton.classList.toggle('hidden', !nodeSelect.value.split(':')[0]);
  };
  const updateFields = () => {
    const type = $('input[name="downloadType"]:checked', wrapper).value;
    const magnet = type === 'magnet';
    const mode = networkInput.value;
    urlLabel.textContent = magnet ? 'Magnet 链接' : '文件下载链接';
    urlInput.placeholder = magnet ? 'magnet:?xt=urn:btih:…' : 'https://example.com/file.zip';
    nameField.classList.toggle('hidden', magnet);
    manualField.classList.toggle('hidden', mode !== 'manual');
    subscriptionField.classList.toggle('hidden', mode !== 'subscription');
    hint.textContent = magnet
      ? '实验性分片用于限制 BT peer 并行度；BT 代理仅支持 SOCKS5，代理模式关闭 DHT、传入连接和直连，不做种。'
      : 'HTTP/HTTPS 多连接需要已知长度、Range 和可靠内容校验器，否则自动使用单连接；文件完整后才写入目标位置。';
  };
  importButton.addEventListener('click', async () => {
    const address = subscriptionInput.value.trim();
    if (!/^https?:\/\//i.test(address)) { toast('请输入 HTTP 或 HTTPS 订阅链接', 'error'); return; }
    importButton.disabled = true;
    importButton.textContent = '导入中…';
    try {
      const result = await api('/api/downloads/subscriptions', { method: 'POST', json: { url: address } });
      state.downloadSubscriptions[result.id] = result;
      const first = result.nodes.find(item => item.supported && (!item.requiresCore || settingsManager.values.fullSubscriptionCore));
      renderNodes(first ? `${result.id}:${first.id}` : '');
      subscriptionStatus.textContent = `已导入 ${result.nodes.length} 个节点 · ${result.credentialStorage === 'keyring' ? '已保存到钥匙串' : '仅本次运行'}；带“需完整核心”的节点需先在设置中启用`;
      toast('订阅导入成功', 'success');
    } catch (error) {
      subscriptionStatus.textContent = error.message;
      toast(error.message, 'error');
    } finally {
      importButton.disabled = false;
      importButton.textContent = '导入订阅';
    }
  });
  nodeSelect.addEventListener('change', () => removeSubscriptionButton.classList.toggle('hidden', !nodeSelect.value.split(':')[0]));
  removeSubscriptionButton.addEventListener('click', async () => {
    const subscriptionId = nodeSelect.value.split(':')[0];
    if (!subscriptionId) return;
    if (!await confirmAction('移除订阅', '将删除该订阅的保存配置和钥匙串内容，正在进行的下载不受影响。', '永久移除', true)) return;
    try {
      await api(`/api/profiles/subscription/${subscriptionId}`, { method: 'DELETE' });
      delete state.downloadSubscriptions[subscriptionId];
      renderNodes();
      subscriptionStatus.textContent = '订阅及其凭据已移除';
      toast('订阅已移除', 'success');
    } catch (error) { toast(error.message, 'error'); }
  });
  for (const [value, title, subtitle] of [['url', '下载链接文件', 'HTTP / HTTPS'], ['magnet', '下载 BT 内容', 'Magnet 链接']]) {
    const label = node('label', { class: 'field choice' });
    const radio = node('input', { type: 'radio', name: 'downloadType', value });
    radio.checked = value === 'url';
    radio.addEventListener('change', updateFields);
    const labelText = node('span', { class: 'setting-label-text' });
    labelText.append(node('strong', { text: title }), node('small', { text: subtitle }));
    if (value === 'magnet') labelText.append(node('span', { class: 'experimental-badge', text: '实验性功能' }));
    label.append(radio, labelText);
    choices.append(label);
  }
  networkInput.addEventListener('change', updateFields);
  wrapper.append(choices, node('div', { style: 'height:16px' }), urlField, nameField, destinationField, segmentsField, networkField, manualField, subscriptionField, hint);
  urlInput.value = preset.url || '';
  nameInput.value = preset.name || '';
  renderNodes(preset.network?.subscriptionId && preset.network?.nodeId ? `${preset.network.subscriptionId}:${preset.network.nodeId}` : '');
  updateFields();
  openModal({ title: '远程下载', eyebrow: 'REMOTE DOWNLOAD', body: wrapper, confirmText: '开始下载', onConfirm: async () => {
    const type = $('input[name="downloadType"]:checked', wrapper).value;
    const link = urlInput.value.trim();
    if (!link) return false;
    if (type === 'url' && !/^https?:\/\//i.test(link)) { toast('请输入 HTTP 或 HTTPS 下载链接', 'error'); return false; }
    if (type === 'magnet' && !/^magnet:\?/i.test(link)) { toast('请输入以 magnet:? 开头的 BT 链接', 'error'); return false; }
    const network = { mode: networkInput.value };
    if (network.mode === 'manual') {
      network.proxyUrl = manualInput.value.trim();
      if (!/^(https?|socks5h?):\/\//i.test(network.proxyUrl)) { toast('请输入有效的 HTTP、HTTPS 或 SOCKS5 代理地址', 'error'); return false; }
      if (type === 'magnet' && !/^socks5h?:\/\//i.test(network.proxyUrl)) { toast('BT 实验代理仅支持 SOCKS5', 'error'); return false; }
    }
    if (network.mode === 'subscription') {
      const [subscriptionId, nodeId] = nodeSelect.value.split(':');
      if (!subscriptionId || !nodeId || nodeSelect.selectedOptions[0]?.disabled) { toast('请选择一个当前可用的订阅节点', 'error'); return false; }
      network.subscriptionId = subscriptionId;
      network.nodeId = nodeId;
    }
    const payload = { url: link, destination: destinationInput.value.trim(), name: type === 'url' ? nameInput.value.trim() : '', network };
    if (segmentsInput.value !== '') payload.segments = Number(segmentsInput.value);
    const result = await api('/api/downloads', { method: 'POST', json: payload });
    state.downloadRequests[result.taskID] = payload;
    toast('下载任务已加入任务中心', 'success');
    $('#taskDrawer').classList.add('open');
    trackTask(result, 'download');
    return true;
  } });
}

async function operation(action, data) {
  if (isRemote()) return api(`/api/remote/operation?${new URLSearchParams({ id: state.source })}`, { method: 'POST', json: { action, ...data } });
  return api('/api/operation', { method: 'POST', json: { action, ...data } });
}

async function renameEntry(entry) {
  const value = await promptValue('重命名', '新名称', entry.name, '扩展名不会改变文件内容。');
  if (!value || value === entry.name) return;
  if (/[/\\\0]/.test(value)) { toast('名称不能包含斜杠', 'error'); return; }
  try {
    await operation('rename', { from: entry.path, to: joinPath(parentPath(entry.path), value) });
    toast('已重命名', 'success');
    await loadDirectory(state.path, true);
  } catch (error) { toast(error.message, 'error'); }
}

async function deleteSelected(entries = selectedEntries()) {
  if (!entries.length) return;
  const names = entries.slice(0, 3).map(item => item.name).join('、');
  const confirmed = await confirmAction('确认删除', `将永久删除 ${entries.length} 项：${names}${entries.length > 3 ? '…' : ''}。此操作无法撤销。`, '永久删除', true);
  if (!confirmed) return;
  try {
    if (isRemote()) {
      for (const entry of entries) {
        await api(`/api/remote/file?${new URLSearchParams({ id: state.source, path: entry.path, directory: String(entry.directory) })}`, { method: 'DELETE' });
      }
    } else {
      await operation('delete', { paths: entries.map(entry => entry.path) });
    }
    toast(`已删除 ${entries.length} 项`, 'success');
    await loadDirectory(state.path, true);
  } catch (error) { toast(error.message, 'error', 6000); }
}

async function showTransfer(mode) {
  const entries = selectedEntries();
  if (!entries.length || isRemote()) return;
  const value = await promptValue(mode === 'copy' ? '复制到' : '移动到', '目标目录（相对于管理根目录）', state.path, '留空表示管理根目录；同名文件会自动保留双方。', { allowEmpty: true });
  if (value === null) return;
  if (!await confirmFileMutation(mode, entries.length, value)) return;
  try {
    const result = await operation(mode, { paths: entries.map(entry => entry.path), destination: value, conflict: 'rename' });
    if (result?.taskID) {
      toast('任务已加入任务中心', 'success');
      $('#taskDrawer').classList.add('open');
      trackTask(result, mode);
    }
  } catch (error) { toast(error.message, 'error'); }
}

async function showCompress(entries = selectedEntries()) {
  if (!entries.length || isRemote()) return;
  const wrapper = node('div');
  const nameField = node('label', { class: 'field', text: '压缩包保存路径' });
  const defaultName = entries.length === 1 ? entries[0].name.replace(/\.[^.]+$/, '') : '归档文件';
  const input = node('input', { value: joinPath(state.path, `${defaultName}.zip`), required: 'required' });
  input.value = joinPath(state.path, `${defaultName}.zip`);
  nameField.append(input);
  const formatField = node('label', { class: 'field', text: '格式' });
  const select = node('select');
  for (const [value, label] of [['zip', 'ZIP · 通用格式'], ['7z', '7z · 高压缩率'], ['tar', 'TAR · 仅打包']]) {
    const option = node('option', { value, text: label }); select.append(option);
  }
  formatField.append(select);
  wrapper.append(nameField, formatField, node('p', { class: 'field-hint', text: '由开源 ip7z/7zip 引擎处理。RAR 仅支持解压，不支持创建。' }));
  select.addEventListener('change', () => { input.value = input.value.replace(/\.(zip|7z|tar)$/i, '') + `.${select.value}`; });
  openModal({ title: `压缩 ${entries.length} 项`, eyebrow: '7-ZIP ARCHIVE', body: wrapper, confirmText: '开始压缩', onConfirm: async () => {
    if (!await confirmFileMutation('compress', entries.length, input.value.trim())) return false;
    const result = await api('/api/archive/compress', { method: 'POST', json: { paths: entries.map(entry => entry.path), destination: input.value.trim(), format: select.value } });
    toast('压缩任务已开始', 'success');
    $('#taskDrawer').classList.add('open');
    trackTask(result, 'compress');
    return true;
  } });
}

async function extractArchive(entry) {
  const cleanName = entry.name.replace(/\.(tar\.(gz|bz2|xz)|zip|7z|rar|tar|tgz|gz)$/i, '') || '解压文件';
  const value = await promptValue('解压压缩包', '目标文件夹', joinPath(state.path, cleanName), '目标必须是不存在的新目录；将使用 7-Zip 安全解压。');
  if (!value) return;
  if (!await confirmFileMutation('extract', 1, value)) return;
  try {
    const result = await api('/api/archive/extract', { method: 'POST', json: { path: entry.path, destination: value } });
    toast('解压任务已开始', 'success');
    $('#taskDrawer').classList.add('open');
    trackTask(result, 'extract');
  } catch (error) { toast(error.message, 'error', 6000); }
}

async function uploadFiles(files) {
  if (!files.length) return;
  if (!await confirmFileMutation('upload', files.length, state.path)) return;
  const list = [...files];
  for (const file of list) uploadOne(file);
}

function uploadOne(file, authRetried = false) {
  const relative = file.webkitRelativePath || file.name;
  const target = joinPath(state.path, relative);
  const id = `upload-${crypto.randomUUID()}`;
  const upload = { id, kind: 'upload', message: file.name, status: 'running', progress: 0, error: '', source: state.source, path: state.path };
  state.uploads.unshift(upload);
  renderTasks();
  $('#taskDrawer').classList.add('open');
  return new Promise(resolve => {
    const xhr = new XMLHttpRequest();
    const base = isRemote() ? '/api/remote/file' : '/api/file';
    const params = new URLSearchParams({ path: target, overwrite: 'false' });
    if (isRemote()) params.set('id', state.source);
    xhr.open('PUT', `${base}?${params}`);
    for (const [key, value] of Object.entries(authHeaders())) xhr.setRequestHeader(key, value);
    xhr.upload.addEventListener('progress', event => {
      if (event.lengthComputable) upload.progress = event.loaded / event.total * 100;
      renderTasks();
    });
    xhr.addEventListener('load', async () => {
      if (xhr.status === 401 && !authRetried) {
        const token = await requestToken();
        if (token) {
          sessionStorage.setItem('gofile-token', token);
          state.uploads = state.uploads.filter(item => item !== upload);
          resolve(uploadOne(file, true));
          return;
        }
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        upload.status = 'succeeded'; upload.progress = 100; upload.message = `${file.name} · 上传完成`;
        toast(`${file.name} 上传完成`, 'success');
        if (state.source === upload.source && state.path === upload.path) await loadDirectory(state.path, true);
      } else {
        upload.status = 'failed';
        try { upload.error = friendlyError(JSON.parse(xhr.responseText).error); } catch { upload.error = `上传失败 (${xhr.status})`; }
        toast(upload.error, 'error');
      }
      renderTasks(); resolve();
    });
    xhr.addEventListener('error', () => { upload.status = 'failed'; upload.error = '网络错误，上传未完成'; renderTasks(); resolve(); });
    xhr.send(file);
  });
}

function fileURL(entry, download = false) {
  const params = new URLSearchParams({ path: entry.path });
  if (download) params.set('download', '1');
  if (isRemote()) {
    params.set('id', state.source);
    return `/api/remote/file?${params}`;
  }
  return `/api/file?${params}`;
}

async function downloadEntries(entries = selectedEntries()) {
  if (!entries.length) return;
  try {
    if (entries.length === 1 && !entries[0].directory) {
      await downloadURL(fileURL(entries[0], true), entries[0].name);
      return;
    }
    if (isRemote()) {
      for (const entry of entries.filter(item => !item.directory)) await downloadURL(fileURL(entry, true), entry.name);
      if (entries.some(item => item.directory)) toast('远程目录请进入后选择文件下载', 'info');
      return;
    }
    toast('正在使用 7-Zip 打包下载…');
    const blob = await apiBlob('/api/download', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ paths: entries.map(entry => entry.path) }) });
    saveBlob(blob, 'GoFile-下载.zip');
  } catch (error) { toast(error.message, 'error'); }
}

async function downloadURL(url, name) {
  saveBlob(await apiBlob(url), name);
}

function saveBlob(blob, name) {
  const url = URL.createObjectURL(blob);
  const anchor = node('a', { href: url, download: name });
  document.body.append(anchor); anchor.click(); anchor.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

async function refreshTasks() {
  try {
    const previous = new Map(state.tasks.map(task => [task.id, task.status]));
    const next = await api('/api/tasks');
    const settled = next.some(task => previous.get(task.id) === 'running' && task.status !== 'running');
    state.tasks = next;
    renderTasks();
    if (settled) loadDirectory(state.path, true);
  } catch {}
}

function trackTask(result, kind) {
  if (!result?.taskID) return;
  state.tasks = state.tasks.filter(task => task.id !== result.taskID);
  state.tasks.push({ id: result.taskID, kind, message: '排队等待资源', status: 'queued', progress: 0, createdAt: new Date().toISOString() });
  renderTasks();
  refreshTasks();
}

function allTasks() {
  return [...state.uploads, ...state.tasks].sort((a, b) => new Date(b.createdAt || 0) - new Date(a.createdAt || 0));
}

function renderTasks() {
  const tasks = allTasks();
  const active = tasks.filter(task => task.status === 'running' || task.status === 'queued').length;
  $('#taskBadge').textContent = active;
  $('#taskBadge').classList.toggle('hidden', active === 0);
  const list = $('#taskList');
  list.replaceChildren();
  if (!tasks.length) {
    list.append(node('div', { class: 'sidebar-empty', text: '暂无任务' }));
    $('.sidebar-empty small', list)?.remove();
    return;
  }
  const labels = { upload: '文件上传', download: '链接 / BT 下载', copy: '复制文件', move: '移动文件', compress: '7-Zip 压缩', extract: '7-Zip 解压' };
  for (const task of tasks.slice(0, 80)) {
    const item = node('div', { class: 'task-item', 'data-status': task.status });
    const top = node('div', { class: 'task-top' });
    const statusIcon = node('span', { class: 'task-status-icon' }); statusIcon.append(icon(task.status === 'succeeded' ? 'check' : task.kind === 'upload' ? 'upload' : task.kind === 'download' ? 'download' : task.kind === 'compress' || task.kind === 'extract' ? 'archive' : 'tasks'));
    const info = node('div', { class: 'task-info' });
    info.append(node('strong', { text: labels[task.kind] || task.kind }), node('small', { text: task.message || '' }));
    top.append(statusIcon, info);
    if ((task.status === 'running' || task.status === 'queued') && task.kind !== 'upload') {
      const cancel = node('button', { class: 'task-cancel', title: task.kind === 'download' ? '暂停/取消下载' : '取消任务' }); cancel.append(icon('close'));
      cancel.addEventListener('click', async () => { await api(`/api/tasks/${task.id}`, { method: 'POST' }); refreshTasks(); });
      top.append(cancel);
    }
    if (task.kind === 'download' && (task.status === 'failed' || task.status === 'cancelled') && state.downloadRequests[task.id]) {
      const resume = node('button', { class: 'task-cancel', title: '从已下载位置续传' }); resume.append(icon('refresh'));
      resume.addEventListener('click', () => showRemoteDownloadDialog(state.downloadRequests[task.id]));
      top.append(resume);
    }
    const track = node('div', { class: 'progress-track' });
    const bar = node('div', { class: 'progress-bar', style: `width:${Math.max(0, Math.min(100, task.progress || 0))}%` });
    track.append(bar); item.append(top, track);
    if (task.error) item.append(node('div', { class: 'task-error', text: task.error }));
    list.append(item);
  }
}

function openEntry(entry) {
  if (entry.directory) { navigate(entry.path); return; }
  if (extension(entry) === 'iso' && !isRemote()) { openISO(entry); return; }
  showPreview(entry);
}

async function showPreview(entry, customURL = '') {
  state.previewEntry = entry;
  state.previewURL = customURL || fileURL(entry);
  $('#previewTitle').textContent = entry.name;
  $('#previewMeta').textContent = `${kindLabel(kindOf(entry))} · ${formatSize(entry.size, false)} · ${formatTime(entry.modTime)}`;
  $('#previewIcon').replaceChildren(icon(iconFor(entry)));
  const download = $('#previewDownload');
  download.dataset.name = entry.name;
  const edit = $('#editImageButton');
  edit.classList.toggle('hidden', kindOf(entry) !== 'image' || extension(entry) === 'svg' || isRemote() || customURL);
  const content = $('#previewContent');
  content.replaceChildren(node('div', { class: 'preview-placeholder' }, [node('span', { class: 'spinner' })]));
  if (!previewDialog.open) previewDialog.showModal();
  const kind = kindOf(entry);
  try {
    if (kind === 'text' || kind === 'code') {
      if (entry.size > 8 * 1024 * 1024) throw new Error('文本超过 8 MB 预览限制，请下载后查看。');
      const blob = await apiBlob(state.previewURL);
      const buffer = await blob.arrayBuffer();
      let text;
      try { text = new TextDecoder('utf-8', { fatal: true }).decode(buffer); }
      catch { text = new TextDecoder('gb18030').decode(buffer); }
      content.replaceChildren(node('pre', { text }));
      return;
    }
    if (kind === 'image') {
      const image = node('img', { alt: entry.name });
      await setMediaSource(image, state.previewURL);
      content.replaceChildren(image);
      return;
    }
    if (kind === 'audio' || kind === 'video') {
      const media = node(kind, { controls: 'controls', playsinline: 'playsinline' });
      await setMediaSource(media, state.previewURL);
      content.replaceChildren(media);
      return;
    }
    if (extension(entry) === 'pdf') {
      const frame = node('iframe', { title: entry.name });
      await setMediaSource(frame, state.previewURL);
      content.replaceChildren(frame);
      return;
    }
    const placeholder = node('div', { class: 'preview-placeholder' });
    placeholder.append(icon('file'), node('h3', { text: '此文件暂不支持直接预览' }), node('p', { text: `${formatSize(entry.size)} · 你可以下载后使用其他应用打开。` }));
    content.replaceChildren(placeholder);
  } catch (error) {
    const placeholder = node('div', { class: 'preview-placeholder' });
    placeholder.append(icon('file'), node('h3', { text: '无法预览文件' }), node('p', { text: error.message }));
    content.replaceChildren(placeholder);
  }
}

async function setMediaSource(element, url) {
  const blob = await apiBlob(url);
  element.src = URL.createObjectURL(blob);
  element.dataset.objectURL = element.src;
}

function closePreview() {
  if (previewDialog.open) previewDialog.close();
}

async function openImageEditor() {
  const entry = state.previewEntry;
  if (!entry || isRemote()) return;
  try {
    const blob = await apiBlob(fileURL(entry));
    const url = URL.createObjectURL(blob);
    const image = new Image();
    image.onload = () => {
      editor = { entry, image, rotation: 0, flip: false };
      drawEditor();
      $('#imageFormat').value = extension(entry) === 'png' ? 'image/png' : 'image/jpeg';
      imageEditor.showModal();
      URL.revokeObjectURL(url);
    };
    image.onerror = () => { URL.revokeObjectURL(url); toast('浏览器无法解码此图片', 'error'); };
    image.src = url;
  } catch (error) { toast(error.message, 'error'); }
}

function drawEditor() {
  if (!editor) return;
  const { image, rotation, flip } = editor;
  const canvas = $('#editCanvas');
  const quarter = rotation % 180 !== 0;
  canvas.width = quarter ? image.naturalHeight : image.naturalWidth;
  canvas.height = quarter ? image.naturalWidth : image.naturalHeight;
  const context = canvas.getContext('2d');
  context.save();
  context.translate(canvas.width / 2, canvas.height / 2);
  context.rotate(rotation * Math.PI / 180);
  context.scale(flip ? -1 : 1, 1);
  context.drawImage(image, -image.naturalWidth / 2, -image.naturalHeight / 2);
  context.restore();
  $('#cropX').value = 0; $('#cropY').value = 0;
  $('#cropX').max = canvas.width - 1; $('#cropY').max = canvas.height - 1;
  $('#cropWidth').value = canvas.width; $('#cropHeight').value = canvas.height;
  $('#cropWidth').max = canvas.width; $('#cropHeight').max = canvas.height;
}

function applyCrop() {
  if (!editor) return;
  const canvas = $('#editCanvas');
  const x = Math.max(0, Number($('#cropX').value));
  const y = Math.max(0, Number($('#cropY').value));
  const width = Math.min(canvas.width - x, Number($('#cropWidth').value));
  const height = Math.min(canvas.height - y, Number($('#cropHeight').value));
  if (width < 1 || height < 1) { toast('裁剪尺寸无效', 'error'); return; }
  const cropped = document.createElement('canvas');
  cropped.width = width; cropped.height = height;
  cropped.getContext('2d').drawImage(canvas, x, y, width, height, 0, 0, width, height);
  const image = new Image();
  image.onload = () => { editor.image = image; editor.rotation = 0; editor.flip = false; drawEditor(); };
  image.src = cropped.toDataURL('image/png');
}

async function saveEditedImage(asCopy) {
  if (!editor) return;
  let target = editor.entry.path;
  const format = $('#imageFormat').value;
  if (asCopy) {
    const ext = ({ 'image/jpeg': 'jpg', 'image/png': 'png', 'image/webp': 'webp' })[format];
    const original = editor.entry.name.replace(/\.[^.]+$/, '');
    const name = await promptValue('图片另存为', '文件路径', joinPath(parentPath(target), `${original}-已编辑.${ext}`));
    if (!name) return;
    target = name;
  } else {
    const confirmed = await confirmAction('覆盖原图', '编辑后的图片将替换原文件，且无法撤销。建议先选择“另存为”。', '覆盖保存', true);
    if (!confirmed) return;
  }
  const canvas = $('#editCanvas');
  const quality = Number($('#imageQuality').value);
  const blob = await new Promise(resolve => canvas.toBlob(resolve, format, quality));
  if (!blob) { toast('图片编码失败', 'error'); return; }
  try {
    const params = new URLSearchParams({ path: target, overwrite: String(!asCopy) });
    await api(`/api/file?${params}`, { method: 'PUT', body: blob });
    toast('图片已保存', 'success');
    imageEditor.close(); closePreview(); await loadDirectory(state.path, true);
  } catch (error) { toast(error.message, 'error', 6000); }
}

async function openISO(entry) {
  try {
    const result = await api(`/api/iso/list?${new URLSearchParams({ path: entry.path })}`);
    state.iso = { entry, entries: result.entries || [], path: '' };
    $('#isoTitle').textContent = entry.name;
    renderISO();
    $('#isoDialog').showModal();
  } catch (error) { toast(error.message, 'error', 6000); }
}

function isoParent(path) { return path.split('/').filter(Boolean).slice(0, -1).join('/'); }

function renderISO() {
  if (!state.iso) return;
  const current = state.iso.path;
  const list = $('#isoList');
  list.replaceChildren();
  const entries = state.iso.entries.filter(entry => isoParent(entry.path) === current);
  entries.sort((a, b) => a.directory !== b.directory ? (a.directory ? -1 : 1) : a.name.localeCompare(b.name, 'zh-CN'));
  for (const entry of entries) {
    const modelEntry = { ...entry, modTime: entry.modified, mime: '' };
    const row = node('div', { class: 'iso-row' });
    const name = node('button', { class: 'name-cell', style: 'border:0;background:transparent;text-align:left' });
    const fileIcon = node('span', { class: `file-icon ${entry.directory ? 'directory' : ''}` }); fileIcon.append(icon(entry.directory ? 'folder' : 'file'));
    name.append(fileIcon, node('span', { class: 'file-name', text: entry.name }));
    name.addEventListener('click', async () => {
      if (entry.directory) { state.iso.path = entry.path; renderISO(); }
      else {
        const previewEntry = { ...entry, path: entry.path, mime: '' };
        const params = new URLSearchParams({ path: state.iso.entry.path, entry: entry.path });
        await showPreview(previewEntry, `/api/iso/file?${params}`);
      }
    });
    row.append(name, node('span', { text: formatSize(entry.size, entry.directory) }));
    const download = node('a', { href: '#', title: '提取此文件' }); download.append(icon('download'));
    download.addEventListener('click', async event => {
      event.preventDefault();
      const destination = await promptValue('提取镜像内容', '目标新目录', joinPath(state.path, `${state.iso.entry.name.replace(/\.iso$/i, '')}-提取`));
      if (!destination) return;
      const result = await api('/api/archive/extract', { method: 'POST', json: { path: state.iso.entry.path, destination, entries: [entry.path] } });
      toast('提取任务已开始', 'success'); $('#taskDrawer').classList.add('open'); trackTask(result, 'extract');
    });
    row.append(download); list.append(row);
  }
  if (!entries.length) list.append(node('div', { class: 'empty-state' }, [node('p', { text: '此目录为空或仅包含未列出的元数据' })]));
  const nav = $('#isoBreadcrumbs'); nav.replaceChildren();
  nav.append(node('button', { class: 'breadcrumb', text: '镜像根目录', onclick: () => { state.iso.path = ''; renderISO(); } }));
  const parts = current.split('/').filter(Boolean);
  parts.forEach((part, index) => {
    nav.append(icon('chevron'), node('button', { class: 'breadcrumb', text: part, onclick: () => { state.iso.path = parts.slice(0, index + 1).join('/'); renderISO(); } }));
  });
}

function renderMap(entries) {
  const svg = $('#mindMap');
  svg.replaceChildren();
  const group = document.createElementNS('http://www.w3.org/2000/svg', 'g');
  group.id = 'mapGroup';
  group.setAttribute('transform', `translate(0 0) scale(${state.mapZoom})`);
  svg.append(group);
  const visible = entries.slice(0, 24);
  const rootName = baseName(state.path) || state.sourceName;
  createMapNode(group, 45, 295, 215, rootName, `${entries.length} 个项目`, true, false);
  const gap = Math.min(76, 610 / Math.max(visible.length, 1));
  visible.forEach((entry, index) => {
    const x = entry.directory ? 430 : 780;
    const columnIndex = visible.slice(0, index + 1).filter(item => item.directory === entry.directory).length - 1;
    const y = 45 + columnIndex * gap;
    const targetX = entry.directory ? x : x;
    const startX = 260;
    const startY = 330;
    const link = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    link.setAttribute('d', `M ${startX} ${startY} C ${startX + 100} ${startY}, ${targetX - 100} ${y + 25}, ${targetX} ${y + 25}`);
    link.setAttribute('class', 'map-link'); group.append(link);
    createMapNode(group, targetX, y, 235, entry.name, entry.directory ? '文件夹 · 点击进入' : `${kindLabel(kindOf(entry))} · ${formatSize(entry.size)}`, false, !entry.directory, () => openEntry(entry));
  });
  if (entries.length > visible.length) {
    createMapNode(group, 430, 640, 235, `另有 ${entries.length - visible.length} 项…`, '请在列表视图查看全部', false, true);
  }
}

function createMapNode(parent, x, y, width, title, subtitle, root, file, click) {
  const group = document.createElementNS('http://www.w3.org/2000/svg', 'g');
  group.setAttribute('class', `map-node ${root ? 'root' : ''} ${file ? 'file' : ''}`);
  group.setAttribute('transform', `translate(${x} ${y})`);
  const rect = document.createElementNS('http://www.w3.org/2000/svg', 'rect');
  rect.setAttribute('width', width); rect.setAttribute('height', 54); rect.setAttribute('rx', 10);
  const text = document.createElementNS('http://www.w3.org/2000/svg', 'text');
  text.setAttribute('x', 15); text.setAttribute('y', 23); text.textContent = title.length > 22 ? `${title.slice(0, 21)}…` : title;
  const meta = document.createElementNS('http://www.w3.org/2000/svg', 'text');
  meta.setAttribute('class', 'node-meta'); meta.setAttribute('x', 15); meta.setAttribute('y', 41); meta.textContent = subtitle;
  group.append(rect, text, meta); parent.append(group);
  if (click) group.addEventListener('click', click);
}

function setView(view) {
  state.view = view;
  localStorage.setItem('gofile-view', view);
  render();
}

const mapPan = { x: 0, y: 0 };
let selectedProtocol = 'webdav';
let mysqlCapabilities = {};

async function refreshRemotes() {
  try {
    const [files, mysql] = await Promise.all([api('/api/remotes'), api('/api/mysql/connections').catch(() => [])]);
    state.remotes = [...files, ...mysql];
    renderRemotes();
  } catch (error) { toast(error.message, 'error'); }
}

function renderRemotes() {
  const list = $('#remoteList'); list.replaceChildren();
  if (!state.remotes.length) {
    const empty = node('div', { class: 'sidebar-empty', text: '尚未连接远程位置' });
    empty.append(node('small', { text: '支持 WebDAV / SMB / FTP / SFTP / MySQL' })); list.append(empty);
    return;
  }
  for (const remote of state.remotes) {
    const wrapper = node('div', { class: 'location-wrapper' });
    const button = node('button', { class: `location ${state.source === remote.id ? 'active' : ''}` });
    const locationIcon = node('span', { class: 'location-icon' }); locationIcon.append(icon('cloud'));
    const storage = remote.credentialStorage === 'keyring' ? '钥匙串' : '仅本次运行';
    const info = node('span'); info.append(node('strong', { text: remote.name }), node('small', { text: `${remote.protocol.toUpperCase()} · ${remote.connected ? '已连接' : '待连接'} · ${storage}` }));
    const dot = node('span', { class: 'active-dot' });
    button.append(locationIcon, info, dot);
    button.addEventListener('click', () => remote.connected ? switchRemote(remote) : reconnectRemote(remote));
    const actions = [];
    if (!remote.connected) actions.push({ label: '重新连接', icon: 'refresh', action: () => reconnectRemote(remote) });
    if (remote.connected) actions.push({ label: '断开连接', icon: 'close', action: () => disconnectRemote(remote) });
    if (remote.credentialStorage === 'keyring') actions.push({ label: '移除保存的位置', icon: 'trash', danger: true, action: () => removeRemoteProfile(remote) });
    button.addEventListener('contextmenu', event => {
      event.preventDefault();
      showMenu(actions, event.clientX, event.clientY);
    });
    const more = node('button', { class: 'icon-btn remote-disconnect', 'aria-label': `${remote.name} 操作`, title: remote.security || '远程位置操作' });
    more.append(icon('more'));
    more.addEventListener('click', event => {
      event.stopPropagation();
      showMenu(actions, event.clientX - 150, event.clientY + 12);
    });
    wrapper.append(button, more);
    list.append(wrapper);
  }
}

function switchLocal() {
  database.close();
  state.source = 'local'; state.sourceName = '本地文件'; state.sourceProtocol = 'local'; state.sourceSecurity = '';
  $('#localLocation').classList.add('active'); renderRemotes();
  navigate(state.startPath);
}

function switchRemote(remote) {
  state.source = remote.id; state.sourceName = remote.name; state.sourceProtocol = remote.protocol; state.sourceSecurity = remote.security;
  $('#localLocation').classList.remove('active'); renderRemotes();
  if (remote.protocol === 'mysql') {
    database.open(remote);
    return;
  }
  database.close();
  navigate('');
}

async function disconnectRemote(remote) {
  const persistent = remote.credentialStorage === 'keyring';
  const confirmed = await confirmAction('断开远程位置', persistent ? `将断开“${remote.name}”，保存的配置和钥匙串凭据会保留，可稍后重新连接。` : `将断开“${remote.name}”，内存中的凭据会清除。`, '断开连接');
  if (!confirmed) return;
  const base = remote.protocol === 'mysql' ? '/api/mysql/connections/' : '/api/remotes/';
  await api(`${base}${remote.id}`, { method: 'DELETE' });
  if (state.source === remote.id) switchLocal();
  await refreshRemotes();
}

async function reconnectRemote(remote) {
  try {
    const info = await api(`/api/profiles/${remote.protocol === 'mysql' ? 'mysql' : 'remote'}/${remote.id}/reconnect`, { method: 'POST', json: {} });
    toast(`已连接 ${info.name}`, 'success');
    await refreshRemotes();
    switchRemote(info);
  } catch (error) { toast(error.message, 'error', 8000); }
}

async function removeRemoteProfile(remote) {
  const confirmed = await confirmAction('移除保存的位置', `将永久移除“${remote.name}”的保存配置和钥匙串凭据，并断开当前会话。此操作无法撤销。`, '永久移除', true);
  if (!confirmed) return;
  await api(`/api/profiles/${remote.protocol === 'mysql' ? 'mysql' : 'remote'}/${remote.id}`, { method: 'DELETE' });
  if (state.source === remote.id) switchLocal();
  toast('保存的位置和凭据已移除', 'success');
  await refreshRemotes();
}

function showRemoteDialog() {
  $('#remoteForm').reset();
  setProtocol('webdav');
  $('#remoteDialog').showModal();
  api('/api/mysql/capabilities').then(result => { mysqlCapabilities = result; }).catch(() => {});
}

function setProtocol(protocol) {
  selectedProtocol = protocol;
  $$('#protocolTabs button').forEach(button => button.classList.toggle('active', button.dataset.protocol === protocol));
  $('#shareField').classList.toggle('hidden', protocol !== 'smb');
  $('#domainField').classList.toggle('hidden', protocol !== 'smb');
  $('#hostKeyField').classList.toggle('hidden', protocol !== 'sftp');
  $('#privateKeyField').classList.toggle('hidden', protocol !== 'sftp');
  $('#mysqlTLSField').classList.toggle('hidden', protocol !== 'mysql');
  $('#mysqlCAField').classList.toggle('hidden', protocol !== 'mysql');
  $('#rootField').firstChild.textContent = protocol === 'mysql' ? '初始数据库（可选）' : '初始路径';
  const address = $('[name="address"]', $('#remoteForm'));
  address.placeholder = ({ webdav: 'https://dav.example.com', smb: '192.168.1.10:445', ftp: '192.168.1.10:21', sftp: '192.168.1.10:22', mysql: '127.0.0.1:3306 或 unix:///tmp/mysql.sock' })[protocol];
  if (protocol === 'mysql' && !address.value) {
    address.value = mysqlCapabilities.sockets?.length ? `unix://${mysqlCapabilities.sockets[0]}` : '127.0.0.1:3306';
    $('[name="tlsMode"]', $('#remoteForm')).value = 'disabled';
  }
  const notes = {
    webdav: 'HTTPS WebDAV 提供传输加密；HTTP WebDAV 为明文连接。默认尝试将凭据保存到系统钥匙串，失败时仅保存在内存。',
    smb: 'SMB 是否加密取决于服务端配置。默认尝试将凭据保存到系统钥匙串，失败时仅保存在内存。',
    ftp: 'FTP 是明文协议，凭据和文件内容可能被网络窃听。默认尝试将凭据保存到系统钥匙串。',
    sftp: 'SFTP 使用 SSH 加密，必须验证 known_hosts 或粘贴服务器主机公钥。私钥默认尝试保存到系统钥匙串，不写入配置文件。',
    mysql: '直接使用本机或远程 MySQL。TLS 验证可保护远程连接；密码默认尝试保存到系统钥匙串，不写入设置或配置文件。',
  };
  $('#remoteNote').textContent = notes[protocol];
}

async function submitRemote(event) {
  event.preventDefault();
  const form = $('#remoteForm');
  const submit = $('#remoteConnectSubmit');
  submit.disabled = true; submit.textContent = '正在连接…';
  const data = new FormData(form);
  const config = { protocol: selectedProtocol };
  for (const [key, value] of data.entries()) config[key] = value;
  if (selectedProtocol === 'smb' && !config.share) { toast('请填写 SMB 共享名', 'error'); submit.disabled = false; submit.textContent = '测试并连接'; return; }
  try {
    let remote;
    if (selectedProtocol === 'mysql') {
      remote = await api('/api/mysql/connections', { method: 'POST', json: { name: config.name, address: config.address, username: config.username, password: config.password, database: config.root, tlsMode: config.tlsMode, caCert: config.caCert } });
    } else {
      remote = await api('/api/remotes', { method: 'POST', json: config });
    }
    $('#remoteDialog').close();
    toast(remote.credentialStorage === 'keyring' ? `已连接 ${remote.name}，凭据已保存到钥匙串` : `已连接 ${remote.name}，凭据仅本次运行保留`, remote.credentialStorage === 'keyring' ? 'success' : 'info', 6000);
    await refreshRemotes(); switchRemote(remote);
  } catch (error) { toast(error.message, 'error', 8000); }
  finally { submit.disabled = false; submit.textContent = '测试并连接'; }
}

function closeMenus() { $('#contextMenu').classList.add('hidden'); }

function showMenu(items, x, y) {
  const menu = $('#contextMenu'); menu.replaceChildren();
  for (const item of items) {
    if (item.separator) { menu.append(node('hr')); continue; }
    const button = node('button', { class: item.danger ? 'context-danger' : '', disabled: item.disabled ? 'disabled' : undefined });
    button.append(icon(item.icon || 'file'), node('span', { text: item.label }));
    button.addEventListener('click', () => { closeMenus(); item.action?.(); });
    menu.append(button);
  }
  menu.classList.remove('hidden');
  const width = 190;
  const height = Math.min(items.length * 38 + 12, window.innerHeight - 16);
  menu.style.left = `${Math.max(8, Math.min(x, window.innerWidth - width - 8))}px`;
  menu.style.top = `${Math.max(8, Math.min(y, window.innerHeight - height - 8))}px`;
}

function showEntryMenu(entry, x, y) {
  const items = [
    { label: entry.directory ? '打开文件夹' : '预览', icon: entry.directory ? 'folder' : 'search', action: () => openEntry(entry) },
  ];
  if (!entry.directory) items.push({ label: '下载', icon: 'download', action: () => downloadEntries([entry]) });
  if (kindOf(entry) === 'image' && extension(entry) !== 'svg' && !isRemote()) items.push({ label: '编辑图片', icon: 'edit', action: async () => { await showPreview(entry); openImageEditor(); } });
  items.push({ label: '重命名', icon: 'edit', action: () => renameEntry(entry) });
  if (!isRemote()) {
    if (['zip', '7z', 'rar', 'tar', 'gz', 'tgz', 'bz2', 'xz'].includes(extension(entry))) items.push({ label: '解压到此目录…', icon: 'archive', action: () => extractArchive(entry) });
    if (extension(entry) === 'iso') items.push({ label: '浏览 ISO 镜像', icon: 'map', action: () => openISO(entry) });
    items.push({ label: '复制到…', icon: 'copy', action: () => { state.selected = new Set([entry.path]); showTransfer('copy'); } });
    items.push({ label: '移动到…', icon: 'cut', action: () => { state.selected = new Set([entry.path]); showTransfer('move'); } });
    items.push({ label: '压缩', icon: 'archive', action: () => showCompress([entry]) });
  }
  items.push({ separator: true }, { label: '删除', icon: 'trash', danger: true, action: () => deleteSelected([entry]) });
  showMenu(items, x, y);
}

function showBackgroundMenu(x, y) {
  const items = [
    { label: '新建文件或文件夹', icon: 'plus', action: showNewDialog },
    { label: '上传文件', icon: 'upload', action: () => fileInput.click() },
    { label: '刷新', icon: 'refresh', action: () => loadDirectory(state.path) },
  ];
  if (state.clipboard && !isRemote()) items.push({ label: state.clipboard.mode === 'copy' ? '粘贴副本' : '移动到这里', icon: 'copy', action: pasteClipboard });
  showMenu(items, x, y);
}

function showMobileMenu(x, y) {
  const count = state.selected.size;
  const local = !isRemote();
  const items = [
    { label: state.view === 'list' ? '切换到导图视图' : '切换到管理视图', icon: state.view === 'list' ? 'map' : 'list', action: () => setView(state.view === 'list' ? 'map' : 'list') },
    { separator: true },
    { label: `下载${count ? ` (${count})` : ''}`, icon: 'download', disabled: count === 0, action: () => downloadEntries() },
    { label: '复制到…', icon: 'copy', disabled: count === 0 || !local, action: () => showTransfer('copy') },
    { label: '移动到…', icon: 'cut', disabled: count === 0 || !local, action: () => showTransfer('move') },
    { label: '压缩', icon: 'archive', disabled: count === 0 || !local, action: () => showCompress() },
    { label: '删除', icon: 'trash', danger: true, disabled: count === 0, action: () => deleteSelected() },
    { separator: true },
    { label: '远程下载', icon: 'download', disabled: !local, action: showRemoteDownloadDialog },
    { label: '新建文件或文件夹', icon: 'plus', action: showNewDialog },
    { label: '上传文件', icon: 'upload', action: () => fileInput.click() },
    { label: '连接远程位置', icon: 'cloud', action: showRemoteDialog },
    { label: '刷新', icon: 'refresh', action: () => loadDirectory(state.path) },
  ];
  if (state.clipboard && local) items.push({ label: state.clipboard.mode === 'copy' ? '粘贴副本' : '移动到这里', icon: 'copy', action: pasteClipboard });
  showMenu(items, x, y);
}

async function pasteClipboard() {
  if (!state.clipboard || isRemote()) return;
  const mode = state.clipboard.mode;
  if (!await confirmFileMutation(mode, state.clipboard.paths.length, state.path)) return;
  try {
    const result = await operation(mode, { paths: state.clipboard.paths, destination: state.path, conflict: 'rename' });
    if (mode === 'move') state.clipboard = null;
    if (result?.taskID) { $('#taskDrawer').classList.add('open'); trackTask(result, mode); }
  } catch (error) { toast(error.message, 'error'); }
}

function closeSidebar() {
  $('#sidebar').classList.remove('open'); $('#sidebarBackdrop').classList.remove('open');
}

function updateMapTransform() {
  const group = $('#mapGroup');
  if (group) group.setAttribute('transform', `translate(${mapPan.x} ${mapPan.y}) scale(${state.mapZoom})`);
  $('#mapZoomReset').textContent = `${Math.round(state.mapZoom * 100)}%`;
}

function bindEvents() {
  $('#localLocation').addEventListener('click', switchLocal);
  $('#globalSearchButton').addEventListener('click', openGlobalSearch);
  $('#closeGlobalSearch').addEventListener('click', closeGlobalSearch);
  $('#globalSearchInput').addEventListener('input', event => {
    clearTimeout(globalTimer);
    const value = event.target.value;
    globalTimer = setTimeout(() => runGlobalSearch(value), 200);
  });
  $('#globalSearchInput').addEventListener('keydown', event => {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      if (!globalResults.length) return;
      const delta = event.key === 'ArrowDown' ? 1 : -1;
      globalIndex = (globalIndex + delta + globalResults.length) % globalResults.length;
      renderGlobalResults();
      $('.global-result.active')?.scrollIntoView({ block: 'nearest' });
    } else if (event.key === 'Enter' && globalResults[globalIndex]) {
      event.preventDefault(); openGlobalResult(globalResults[globalIndex]);
    } else if (event.key === 'Escape') closeGlobalSearch();
  });
  $('#globalSearchDialog').addEventListener('close', () => globalController?.abort());
  $('#brandHome').addEventListener('click', event => { event.preventDefault(); switchLocal(); });
  $('#refreshButton').addEventListener('click', () => loadDirectory(state.path));
  $('#remoteDownloadButton').addEventListener('click', showRemoteDownloadDialog);
  for (const id of ['startOnboarding', 'skipOnboarding', 'closeOnboarding']) {
    document.querySelector(`#${id}`).addEventListener('click', () => document.querySelector('#onboardingDialog').close());
  }
  document.querySelector('#onboardingDialog').addEventListener('close', completeOnboarding);
  $('#newButton').addEventListener('click', showNewDialog);
  $('#emptyNewFolder').addEventListener('click', showNewDialog);
  $('#uploadButton').addEventListener('click', () => fileInput.click());
  $('#emptyUpload').addEventListener('click', () => fileInput.click());
  $('#loadMore').addEventListener('click', () => { if (!state.loading && state.nextCursor) loadDirectory(state.path, true, true); });
  fileInput.addEventListener('change', () => { uploadFiles(fileInput.files); fileInput.value = ''; });
  $('#downloadButton').addEventListener('click', () => downloadEntries());
  $('#copyButton').addEventListener('click', () => showTransfer('copy'));
  $('#moveButton').addEventListener('click', () => showTransfer('move'));
  $('#archiveButton').addEventListener('click', () => showCompress());
  $('#deleteButton').addEventListener('click', () => deleteSelected());
  $('#selectAll').addEventListener('change', event => {
    state.selected = event.target.checked ? new Set(visibleEntries().map(entry => entry.path)) : new Set();
    renderSelection();
  });
  $$('.sort-button').forEach(button => button.addEventListener('click', () => {
    if (state.sort === button.dataset.sort) state.descending = !state.descending;
    else { state.sort = button.dataset.sort; state.descending = false; }
    render();
  }));
  $('#listViewButton').addEventListener('click', () => setView('list'));
  $('#mapViewButton').addEventListener('click', () => setView('map'));
  $('#searchInput').addEventListener('input', event => {
    clearTimeout(searchTimer);
    const value = event.target.value;
    searchTimer = setTimeout(() => search(value), 280);
  });
  $('#clearSearch').addEventListener('click', () => { $('#searchInput').value = ''; loadDirectory(state.path); });
  $('#fileSurface').addEventListener('contextmenu', event => { if (!event.target.closest('.file-row')) { event.preventDefault(); showBackgroundMenu(event.clientX, event.clientY); } });
  $('#mobileMore').addEventListener('click', event => {
    event.stopPropagation();
    showMobileMenu(event.clientX - 170, event.clientY + 20);
  });
  $('#taskToggle').addEventListener('click', () => { $('#taskDrawer').classList.toggle('open'); refreshTasks(); });
  $('#closeTasks').addEventListener('click', () => $('#taskDrawer').classList.remove('open'));
  $('#themeToggle').addEventListener('click', toggleTheme);
  $('#connectButton').addEventListener('click', showRemoteDialog);
  $('#addRemote').addEventListener('click', showRemoteDialog);
  $('#closeRemote').addEventListener('click', () => $('#remoteDialog').close());
  $('#cancelRemote').addEventListener('click', () => $('#remoteDialog').close());
  $('#remoteForm').addEventListener('submit', submitRemote);
  $$('#protocolTabs button').forEach(button => button.addEventListener('click', () => setProtocol(button.dataset.protocol)));
  $('#closePreview').addEventListener('click', closePreview);
  $('#previewDownload').addEventListener('click', () => {
    if (state.previewEntry) downloadURL(state.previewURL, state.previewEntry.name).catch(error => toast(error.message, 'error'));
  });
  $('#editImageButton').addEventListener('click', openImageEditor);
  $('#closeEditor').addEventListener('click', () => imageEditor.close());
  $('#rotateImage').addEventListener('click', () => { if (editor) { editor.rotation = (editor.rotation + 90) % 360; drawEditor(); } });
  $('#flipImage').addEventListener('click', () => { if (editor) { editor.flip = !editor.flip; drawEditor(); } });
  $('#applyCrop').addEventListener('click', applyCrop);
  $('#saveImage').addEventListener('click', () => saveEditedImage(false));
  $('#saveImageCopy').addEventListener('click', () => saveEditedImage(true));
  $('#closeISO').addEventListener('click', () => $('#isoDialog').close());
  $('#closeISOBottom').addEventListener('click', () => $('#isoDialog').close());
  $('#extractISO').addEventListener('click', () => { if (state.iso) extractArchive(state.iso.entry); });
  $('#sidebarToggle').addEventListener('click', () => { $('#sidebar').classList.add('open'); $('#sidebarBackdrop').classList.add('open'); });
  $('#sidebarBackdrop').addEventListener('click', closeSidebar);
  $('#mapZoomIn').addEventListener('click', () => { state.mapZoom = Math.min(1.8, state.mapZoom + .15); updateMapTransform(); });
  $('#mapZoomOut').addEventListener('click', () => { state.mapZoom = Math.max(.5, state.mapZoom - .15); updateMapTransform(); });
  $('#mapZoomReset').addEventListener('click', () => { state.mapZoom = 1; mapPan.x = 0; mapPan.y = 0; updateMapTransform(); });
  let dragMap = null;
  $('#mindMap').addEventListener('pointerdown', event => {
    if (event.target.closest('.map-node')) return;
    dragMap = { x: event.clientX, y: event.clientY, panX: mapPan.x, panY: mapPan.y };
    event.currentTarget.setPointerCapture(event.pointerId);
  });
  $('#mindMap').addEventListener('pointermove', event => {
    if (!dragMap) return;
    const rect = event.currentTarget.getBoundingClientRect();
    mapPan.x = dragMap.panX + (event.clientX - dragMap.x) * 1200 / rect.width;
    mapPan.y = dragMap.panY + (event.clientY - dragMap.y) * 700 / rect.height;
    updateMapTransform();
  });
  $('#mindMap').addEventListener('pointerup', () => { dragMap = null; });
  $('#mindMap').addEventListener('wheel', event => {
    event.preventDefault(); state.mapZoom = Math.max(.5, Math.min(1.8, state.mapZoom + (event.deltaY < 0 ? .08 : -.08))); updateMapTransform();
  }, { passive: false });
  const surface = $('#fileSurface');
  surface.addEventListener('dragenter', event => { event.preventDefault(); dragDepth++; $('#dropOverlay').classList.remove('hidden'); });
  surface.addEventListener('dragover', event => { event.preventDefault(); event.dataTransfer.dropEffect = 'copy'; });
  surface.addEventListener('dragleave', event => { event.preventDefault(); if (--dragDepth <= 0) { dragDepth = 0; $('#dropOverlay').classList.add('hidden'); } });
  surface.addEventListener('drop', event => {
    event.preventDefault(); dragDepth = 0; $('#dropOverlay').classList.add('hidden');
    uploadFiles(event.dataTransfer.files);
  });
  document.addEventListener('click', event => { if (!event.target.closest('#contextMenu')) closeMenus(); });
  document.addEventListener('keydown', handleKeyboard);
  for (const dialog of [previewDialog, imageEditor, $('#isoDialog')]) {
    dialog.addEventListener('click', event => { if (event.target === dialog) dialog.close(); });
  }
}

function showOnboarding() {
  document.querySelector('#onboardingDialog').showModal();
}

function maybeShowOnboarding() {
  try {
    if (!localStorage.getItem('gofile-onboarding-complete')) showOnboarding();
  } catch {}
}

function completeOnboarding() {
  try { localStorage.setItem('gofile-onboarding-complete', '1'); } catch {}
}

function toggleTheme() {
  appearanceManager.cycleTheme();
}

async function handleKeyboard(event) {
  const command = event.metaKey || event.ctrlKey;
  if (command && event.key.toLowerCase() === 'k') { event.preventDefault(); openGlobalSearch(); return; }
  const editing = event.target.closest('input,textarea,select,[contenteditable="true"]');
  if (editing || $('dialog[open]')) return;
  if (event.key === '/' && !command) { event.preventDefault(); $('#searchInput').focus(); return; }
  if (command && event.key.toLowerCase() === 'a') { event.preventDefault(); state.selected = new Set(visibleEntries().map(entry => entry.path)); renderSelection(); return; }
  if (command && event.shiftKey && event.key.toLowerCase() === 'n') { event.preventDefault(); showNewDialog(); return; }
  if (command && event.key.toLowerCase() === 'c' && !isRemote()) { event.preventDefault(); state.clipboard = { mode: 'copy', paths: [...state.selected] }; toast('已复制到内部剪贴板'); return; }
  if (command && event.key.toLowerCase() === 'x' && !isRemote()) { event.preventDefault(); state.clipboard = { mode: 'move', paths: [...state.selected] }; toast('已剪切，使用 ⌘V 移动'); return; }
  if (command && event.key.toLowerCase() === 'v') { event.preventDefault(); pasteClipboard(); return; }
  if (event.key === 'F2' && state.selected.size === 1) { event.preventDefault(); renameEntry(selectedEntries()[0]); return; }
  if ((event.key === 'Delete' || event.key === 'Backspace') && state.selected.size) { event.preventDefault(); deleteSelected(); return; }
  if (event.key.toLowerCase() === 'v' && !command) setView(state.view === 'list' ? 'map' : 'list');
}

const appearanceManager = new AppearanceManager({ api, apiBlob, toast, confirmAction });
const settingsManager = new SettingsManager({ api, toast, confirmAction, appearance: appearanceManager, onOpenOnboarding: showOnboarding, onMySQLChange: values => {
  $('[data-protocol="mysql"]').classList.toggle('hidden', !values.mysqlEnabled);
  if (!values.mysqlEnabled && isMySQL()) switchLocal();
  refreshRemotes();
} });
const database = new DatabaseWorkspace({ api, node, icon, toast, confirmAction, openModal, refreshRemotes, getSettings: () => settingsManager.values });

async function init() {
  await appearanceManager.init();
  await settingsManager.init();
  bindEvents();
  maybeShowOnboarding();
  try {
    const config = await api('/api/config');
    $('#rootPathLabel').textContent = config.rootPath || config.rootName || '当前管理目录';
    state.startPath = config.startPath || '';
  } catch (error) { toast(error.message, 'error'); }
  await Promise.all([loadDirectory(state.startPath), refreshRemotes(), refreshTasks()]);
  setInterval(async () => {
    const activeBefore = state.tasks.some(task => task.status === 'running');
    await refreshTasks();
    const activeAfter = state.tasks.some(task => task.status === 'running');
    if (activeBefore && !activeAfter) loadDirectory(state.path, true);
  }, 1500);
}

init();
