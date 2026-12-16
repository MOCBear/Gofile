const LOCAL_KEY = 'gofile-preferences';
const LOCAL_DEFAULTS = { theme: 'system', opacity: .75, blur: 0, reduceMotion: false };
const ALLOWED_IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/webp']);
const MAX_CANDIDATES = 3;
const API_FETCH_URL = '/api/appearance/backgrounds/fetch';
const CURRENT_BACKGROUND_URL = '/api/appearance/backgrounds/current';
const DEFAULT_FAVICON = '/favicon.svg';

const BUILTIN_BACKGROUNDS = {
  default: { image: 'none', size: 'cover' },
  aurora: { image: 'radial-gradient(circle at 15% 20%, rgba(91,91,214,.35), transparent 40%), radial-gradient(circle at 85% 75%, rgba(37,166,117,.2), transparent 42%)', size: 'cover' },
  grid: { image: 'linear-gradient(rgba(91,91,214,.06) 1px, transparent 1px), linear-gradient(90deg, rgba(91,91,214,.06) 1px, transparent 1px)', size: '32px 32px' },
};

function element(id) {
  return document.getElementById(id);
}

function clamp(value, min, max) {
  return Math.min(max, Math.max(min, value));
}

function isHttpsAddress(value) {
  try {
    const url = new URL(value);
    return url.protocol === 'https:' && Boolean(url.hostname) && !url.username && !url.password;
  } catch {
    return false;
  }
}

function dataURLToBlob(value) {
  if (value instanceof Blob) return value;
  if (typeof value !== 'string' || !value.startsWith('data:')) return null;
  const comma = value.indexOf(',');
  if (comma < 0) return null;
  const header = value.slice(5, comma);
  const type = header.split(';')[0] || 'application/octet-stream';
  const base64 = header.split(';').includes('base64');
  try {
    if (!base64) return new Blob([decodeURIComponent(value.slice(comma + 1))], { type });
    const binary = atob(value.slice(comma + 1));
    const bytes = new Uint8Array(binary.length);
    for (let index = 0; index < binary.length; index++) bytes[index] = binary.charCodeAt(index);
    return new Blob([bytes], { type });
  } catch {
    return null;
  }
}

async function decodeImageURL(url) {
  const image = new Image();
  image.decoding = 'async';
  image.src = url;
  if (typeof image.decode === 'function') {
    await image.decode();
  } else {
    await new Promise((resolve, reject) => {
      image.onload = resolve;
      image.onerror = () => reject(new Error('图片解码失败'));
      if (image.complete) resolve();
    });
  }
  if (!image.naturalWidth || !image.naturalHeight) throw new Error('图片尺寸无效');
  return image;
}

async function makeThumbnail(blob, maxSize = 320) {
  const url = URL.createObjectURL(blob);
  try {
    const image = await decodeImageURL(url);
    const width = image.naturalWidth;
    const height = image.naturalHeight;
    const scale = Math.min(1, maxSize / Math.max(width, height));
    const canvas = document.createElement('canvas');
    canvas.width = Math.max(1, Math.round(width * scale));
    canvas.height = Math.max(1, Math.round(height * scale));
    const context = canvas.getContext('2d');
    if (!context) return null;
    context.drawImage(image, 0, 0, canvas.width, canvas.height);
    return await new Promise(resolve => canvas.toBlob(resolve, 'image/webp', .82));
  } finally {
    URL.revokeObjectURL(url);
  }
}

function readStoredLegacyBackground() {
  if (!('indexedDB' in window)) return Promise.resolve({ ok: false });
  return new Promise(resolve => {
    let request;
    try {
      request = indexedDB.open('gofile-preferences', 1);
    } catch {
      resolve({ ok: false });
      return;
    }
    request.onupgradeneeded = () => {
      try {
        if (!request.result.objectStoreNames.contains('background')) request.result.createObjectStore('background');
      } catch {}
    };
    request.onerror = () => resolve({ ok: false });
    request.onblocked = () => resolve({ ok: false });
    request.onsuccess = () => {
      const database = request.result;
      if (!database.objectStoreNames.contains('background')) {
        database.close();
        resolve({ ok: true, value: null });
        return;
      }
      try {
        const transaction = database.transaction('background', 'readonly');
        const get = transaction.objectStore('background').get('image');
        get.onsuccess = () => {
          const value = get.result || null;
          database.close();
          resolve({ ok: true, value });
        };
        get.onerror = () => {
          database.close();
          resolve({ ok: false });
        };
      } catch {
        database.close();
        resolve({ ok: false });
      }
    };
  });
}

function clearStoredLegacyBackground() {
  if (!('indexedDB' in window)) return Promise.resolve();
  return new Promise(resolve => {
    let request;
    try {
      request = indexedDB.open('gofile-preferences', 1);
    } catch {
      resolve();
      return;
    }
    request.onupgradeneeded = () => {
      try {
        if (!request.result.objectStoreNames.contains('background')) request.result.createObjectStore('background');
      } catch {}
    };
    request.onerror = () => resolve();
    request.onsuccess = () => {
      const database = request.result;
      if (!database.objectStoreNames.contains('background')) {
        database.close();
        resolve();
        return;
      }
      try {
        const transaction = database.transaction('background', 'readwrite');
        transaction.objectStore('background').delete('image');
        transaction.oncomplete = () => {
          database.close();
          resolve();
        };
        transaction.onerror = () => {
          database.close();
          resolve();
        };
      } catch {
        database.close();
        resolve();
      }
    };
  });
}

export class AppearanceManager {
  constructor({ api, apiBlob, toast, confirmAction }) {
    this.api = api;
    this.apiBlob = apiBlob;
    this.toast = toast;
    this.confirmAction = confirmAction;
    this.local = { ...LOCAL_DEFAULTS };
    this.state = null;
    this.mediaQuery = null;

    this.backgroundGeneration = 0;
    this.activeBackgroundURL = '';
    this.appliedVisualKey = '';
    this.appliedScheduleKey = '';

    this.pendingOperations = 0;
    this.mutationChain = Promise.resolve();

    this.apiDirty = false;
    this.apiInputRevision = 0;
    this.apiStatusOverride = '';

    this.candidates = [];
    this.candidateIndex = 0;
    this.candidateBusy = false;
    this.candidateAbort = null;
    this.candidateRequestId = 0;
    this.candidateSequence = 0;

    this.carousel = {
      gen: 0,
      active: false,
      timer: null,
      queue: [],
      pending: 0,
      waiters: [],
      running: false,
      errorNotified: false,
      current: null,
      controller: null,
    };

    this.historyToken = 0;
    this.historyLoadedToken = 0;
    this.historyLoadingToken = 0;
    this.historyEntries = [];
    this.historyObjectURLs = [];
    this.historyKey = '';
    this.historyActionBusy = false;

    this.brandingSignature = '';
    this.brandingGeneration = 0;
    this.brandAssetURLs = { siteLogo: '', appIcon: '' };

    this.legacyBackground = undefined;
    this.legacyImage = null;
    this.legacyAutoAttempted = false;
    this.legacyLoaded = false;
  }

  get stateBusy() {
    return this.pendingOperations > 0;
  }

  async init() {
    this.loadLocalPreferences();
    this.bindEvents();
    this.mediaQuery = typeof matchMedia === 'function' ? matchMedia('(prefers-color-scheme: dark)') : null;
    this.applyLocalEffects();
    this.syncLocalControls();
    const mediaListener = () => {
      if (this.local.theme === 'system') this.applyLocalEffects();
    };
    if (this.mediaQuery?.addEventListener) this.mediaQuery.addEventListener('change', mediaListener);
    else if (this.mediaQuery?.addListener) this.mediaQuery.addListener(mediaListener);

    try {
      const next = await this.api('/api/appearance');
      this.applyServerState(next);
    } catch (error) {
      this.toast(`无法读取外观设置：${error.message}`, 'error');
    }
    try {
      await this.loadLegacyBackground();
    } catch {}
    await this.autoImportLegacy();
    this.render();
    this.syncAvailability();
  }

  bindEvents() {
    element('settingTheme').addEventListener('change', () => this.onLocalInput());
    for (const id of ['settingBackgroundOpacity', 'settingBackgroundBlur']) {
      element(id).addEventListener('input', () => this.onLocalInput());
    }
    element('settingReduceMotion').addEventListener('change', () => this.onLocalInput());

    element('settingBackground').addEventListener('change', () => this.onModeChange());
    element('settingBackgroundFile').addEventListener('change', event => this.onBackgroundFile(event));
    element('settingLegacyImport').addEventListener('click', () => this.importLegacy());

    element('settingApiUrl').addEventListener('input', () => this.onApiInput());
    element('settingApiUrl').addEventListener('keydown', event => {
      if (event.key === 'Enter') {
        event.preventDefault();
        void this.saveApiUrl();
      }
    });
    element('settingApiSave').addEventListener('click', () => this.saveApiUrl());
    element('settingApiInterval').addEventListener('change', () => this.saveCarouselInterval());
    element('settingApiAutoplay').addEventListener('change', () => this.saveCarouselAutoplay());
    element('settingApiFetch').addEventListener('click', () => this.fetchCandidate());
    element('settingApiUse').addEventListener('click', () => this.useCandidate());
    element('settingApiDiscard').addEventListener('click', () => this.discardCandidates());
    element('settingCarouselNext').addEventListener('click', () => this.manualCarouselNext());
    element('settingCarouselPin').addEventListener('click', () => this.pinCarouselSlide());

    element('settingHistoryEnabled').addEventListener('change', () => this.onHistoryToggle());
    element('settingHistoryList').addEventListener('click', event => this.onHistoryClick(event));

    element('settingSiteLogo').addEventListener('change', event => this.onBrandFile(event, 'site-logo'));
    element('settingAppIcon').addEventListener('change', event => this.onBrandFile(event, 'app-icon'));
    element('settingSiteLogoPick').addEventListener('click', () => {
      if (!this.stateBusy) element('settingSiteLogo').click();
    });
    element('settingAppIconPick').addEventListener('click', () => {
      if (!this.stateBusy) element('settingAppIcon').click();
    });
    element('settingSiteLogoReset').addEventListener('click', () => this.removeBrand('site-logo'));
    element('settingAppIconReset').addEventListener('click', () => this.removeBrand('app-icon'));

    document.querySelectorAll('.settings-category[data-category="appearance"]').forEach(button => {
      button.addEventListener('click', () => {
        setTimeout(() => this.scheduleHistoryThumbs(), 0);
      });
    });
    document.addEventListener('visibilitychange', () => this.onVisibilityChange());
    window.addEventListener('pagehide', event => {
      if (!event.persisted) this.cleanupObjectURLs();
    });
  }

  loadLocalPreferences() {
    let stored = {};
    try { stored = JSON.parse(localStorage.getItem(LOCAL_KEY) || '{}') || {}; } catch {}
    this.legacyBackground = Object.prototype.hasOwnProperty.call(stored, 'background') ? stored.background : undefined;
    const theme = ['system', 'light', 'dark'].includes(stored.theme) ? stored.theme : LOCAL_DEFAULTS.theme;
    const opacity = Number.isFinite(Number(stored.opacity)) ? clamp(Number(stored.opacity), .2, 1) : LOCAL_DEFAULTS.opacity;
    const blur = Number.isFinite(Number(stored.blur)) ? clamp(Number(stored.blur), 0, 16) : LOCAL_DEFAULTS.blur;
    this.local = { theme, opacity, blur, reduceMotion: Boolean(stored.reduceMotion) };
  }

  saveLocalPreferences() {
    let stored = {};
    try { stored = JSON.parse(localStorage.getItem(LOCAL_KEY) || '{}') || {}; } catch {}
    try {
      // 未完成迁移时保留旧版 background 标记，避免后续本地设置保存丢失导入入口。
      localStorage.setItem(LOCAL_KEY, JSON.stringify({ ...stored, ...this.local }));
    } catch {}
  }

  forgetLegacyMarker() {
    try {
      const stored = JSON.parse(localStorage.getItem(LOCAL_KEY) || '{}') || {};
      if (Object.prototype.hasOwnProperty.call(stored, 'background')) {
        delete stored.background;
        localStorage.setItem(LOCAL_KEY, JSON.stringify(stored));
      }
    } catch {}
    this.legacyBackground = undefined;
  }

  syncLocalControls() {
    const theme = element('settingTheme');
    if (theme) theme.value = this.local.theme;
    const opacity = element('settingBackgroundOpacity');
    if (opacity) opacity.value = String(this.local.opacity);
    const blur = element('settingBackgroundBlur');
    if (blur) blur.value = String(this.local.blur);
    const motion = element('settingReduceMotion');
    if (motion) motion.checked = this.local.reduceMotion;
  }

  onLocalInput() {
    const theme = element('settingTheme').value;
    const opacity = clamp(Number(element('settingBackgroundOpacity').value) || LOCAL_DEFAULTS.opacity, .2, 1);
    const blur = clamp(Number(element('settingBackgroundBlur').value) || 0, 0, 16);
    this.local = {
      theme: ['system', 'light', 'dark'].includes(theme) ? theme : LOCAL_DEFAULTS.theme,
      opacity,
      blur,
      reduceMotion: element('settingReduceMotion').checked,
    };
    this.saveLocalPreferences();
    this.applyLocalEffects();
    this.setHeaderStatus('已保存到当前浏览器');
  }

  applyLocalEffects() {
    const dark = this.local.theme === 'dark' || (this.local.theme === 'system' && Boolean(this.mediaQuery?.matches));
    document.documentElement.dataset.theme = dark ? 'dark' : 'light';
    document.querySelector('#themeToggle use')?.setAttribute('href', dark ? '#i-sun' : '#i-moon');
    document.body.dataset.reduceMotion = String(this.local.reduceMotion);
    document.body.style.setProperty('--gofile-bg-opacity', this.local.opacity);
    document.body.style.setProperty('--gofile-bg-blur', `${this.local.blur}px`);
  }

  cycleTheme() {
    const dark = document.documentElement.dataset.theme === 'dark';
    this.local.theme = dark ? 'light' : 'dark';
    this.saveLocalPreferences();
    this.applyLocalEffects();
    this.syncLocalControls();
    this.setHeaderStatus('已保存到当前浏览器');
  }

  setHeaderStatus(text, state = '') {
    const status = element('settingsSaveStatus');
    if (!status) return;
    status.textContent = text;
    status.dataset.state = state;
  }

  /* ---------- legacy browser background ---------- */

  async loadLegacyBackground() {
    if (this.legacyLoaded || this.legacyBackground === undefined) return;
    this.legacyLoaded = true;
    const result = await readStoredLegacyBackground();
    if (!result.ok) return;
    if (!result.value) {
      // 没有旧图片可导入；旧内建背景选择不作为服务端外观迁移。
      this.forgetLegacyMarker();
      return;
    }
    const blob = dataURLToBlob(result.value);
    if (!blob) {
      this.forgetLegacyMarker();
      return;
    }
    this.legacyImage = blob;
    this.syncAvailability();
  }

  async forgetLegacyImage() {
    await clearStoredLegacyBackground();
    this.forgetLegacyMarker();
    this.legacyImage = null;
    this.syncAvailability();
  }

  serverLooksFresh() {
    const state = this.state;
    return Boolean(state) && state.mode === 'default' && state.historyEnabled && !state.current &&
      state.history.length === 0 && !state.api.url && !state.branding.siteLogo && !state.branding.appIcon;
  }

  async autoImportLegacy() {
    if (!this.legacyImage || !this.state || this.legacyAutoAttempted) return;
    if (this.legacyBackground !== 'custom' || !this.serverLooksFresh()) return;
    this.legacyAutoAttempted = true;
    try {
      await this.startStateMutation(async () => {
        await this.uploadImageBlob(this.legacyImage);
      });
      await this.forgetLegacyImage();
      this.toast('已导入旧版本地背景', 'success');
    } catch (error) {
      this.toast(`未能自动导入旧版背景，可在外观中重试：${error.message}`, 'error');
    }
  }

  async importLegacy() {
    if (!this.legacyImage || !this.state || this.stateBusy) return;
    const confirmed = await this.confirmAction('导入旧版背景', '将把当前浏览器中保存的旧背景上传到服务端并设为当前背景；如果历史背景已开启，也会加入历史。上传成功后才会删除浏览器中的旧副本。', '导入', true);
    if (!confirmed) return;
    try {
      await this.startStateMutation(async () => {
        await this.uploadImageBlob(this.legacyImage);
      });
      await this.forgetLegacyImage();
      this.toast('旧版背景已导入', 'success');
    } catch (error) {
      this.toast(`导入失败：${error.message}`, 'error');
    }
  }

  /* ---------- state loading and rendering ---------- */

  applyServerState(next) {
    const previous = this.state;
    this.state = next;
    if (previous && previous.api.url !== next.api.url) this.clearCandidates();
    this.render();
    this.applyVisuals();
  }

  render() {
    const state = this.state;
    if (!state) {
      this.syncAvailability();
      return;
    }
    this.renderMode();
    const apiInput = element('settingApiUrl');
    if (apiInput && !this.apiDirty) apiInput.value = state.api.url;
    const interval = element('settingApiInterval');
    if (interval && document.activeElement !== interval) interval.value = String(state.api.intervalSeconds);
    const autoplay = element('settingApiAutoplay');
    if (autoplay) autoplay.checked = Boolean(state.api.autoplay);
    this.renderHistory();
    this.syncAvailability();
  }

  renderMode() {
    const select = element('settingBackground');
    if (!select) return;
    const state = this.state;
    if (!state) {
      select.disabled = true;
      return;
    }
    const imageOption = select.querySelector('option[value="image"]');
    const carouselOption = select.querySelector('option[value="carousel"]');
    if (imageOption) imageOption.disabled = !state.current;
    if (carouselOption) carouselOption.disabled = !state.api.url;
    if ([...select.options].some(option => option.value === state.mode)) select.value = state.mode;
    const notes = {
      default: '使用默认背景。',
      aurora: '使用内建极光渐变，不占用图片额度。',
      grid: '使用内建低对比网格，不占用图片额度。',
      image: '正在显示已保存的背景图片；可在下方上传、选择历史或确认 API 单图。',
      carousel: '正在使用 API 轮播背景；轮播图片临时显示，不会自动写入历史。',
    };
    const extras = [];
    if (!state.current) extras.push('尚未保存图片，可先上传或在 API 单图中确认一张。');
    if (!state.api.url) extras.push('保存 API 地址后可使用轮播。');
    const note = element('settingBackgroundNote');
    if (note) note.textContent = [notes[state.mode] || '', ...extras].filter(Boolean).join(' ');
  }

  canFetchCandidate() {
    return Boolean(this.state?.api.url) && !this.apiDirty;
  }

  updateApiStatus() {
    const status = element('settingApiStatus');
    if (!status) return;
    let message;
    if (!this.state) message = '无法读取服务端外观设置。';
    else if (this.candidateBusy) message = '正在获取下一张候选图…';
    else if (this.apiStatusOverride) message = this.apiStatusOverride;
    else if (this.candidates.length) message = `已缓存 ${this.candidates.length} 张候选，当前为第 ${this.candidateIndex + 1} 张；确认后才会应用。`;
    else if (!this.state.api.url) message = '尚未配置 API 地址。';
    else if (this.apiDirty) message = 'API 地址已修改，保存后才能获取新图。';
    else message = '尚未获取候选图。';
    status.textContent = message;
  }

  syncAvailability() {
    const has = Boolean(this.state);
    const busy = this.stateBusy;
    const set = (id, disabled) => {
      const node = element(id);
      if (node) node.disabled = disabled;
    };
    const mode = element('settingBackground');
    if (mode) mode.disabled = !has || busy;
    for (const id of ['settingBackgroundFile', 'settingApiUrl', 'settingApiSave', 'settingApiInterval', 'settingApiAutoplay']) {
      set(id, !has || busy);
    }
    set('settingHistoryEnabled', !has || busy);
    for (const id of ['settingSiteLogo', 'settingAppIcon']) set(id, !has || busy);
    set('settingSiteLogoPick', !has || busy);
    set('settingAppIconPick', !has || busy);
    set('settingSiteLogoReset', !has || busy || !this.state?.branding.siteLogo);
    set('settingAppIconReset', !has || busy || !this.state?.branding.appIcon);
    const legacy = element('settingLegacyImport');
    if (legacy) {
      legacy.classList.toggle('hidden', !this.legacyImage);
      legacy.disabled = !this.legacyImage || !has || busy;
    }
    const fetch = element('settingApiFetch');
    if (fetch) fetch.disabled = !has || busy || this.candidateBusy || !this.canFetchCandidate();
    const use = element('settingApiUse');
    if (use) use.disabled = !has || busy || this.candidateBusy || !this.candidates.length;
    const discard = element('settingApiDiscard');
    if (discard) discard.disabled = !has || busy || this.candidateBusy || !this.candidates.length;
    for (const button of document.querySelectorAll('#settingApiCandidates button')) {
      button.disabled = busy || this.candidateBusy;
    }
    for (const entry of this.historyEntries) {
      for (const button of entry.buttons) button.disabled = busy || this.historyActionBusy;
    }
    const showCarouselControls = has && this.state.mode === 'carousel';
    const next = element('settingCarouselNext');
    if (next) {
      next.classList.toggle('hidden', !showCarouselControls);
      next.disabled = !has || busy || !this.carousel.active;
    }
    const pin = element('settingCarouselPin');
    if (pin) {
      pin.classList.toggle('hidden', !showCarouselControls);
      pin.disabled = !has || busy || !this.carousel.current;
    }
    this.updateApiStatus();
  }

  startStateMutation(task) {
    this.pendingOperations++;
    this.syncAvailability();
    const run = this.mutationChain.then(task, task);
    this.mutationChain = run.catch(() => {});
    return run.finally(() => {
      this.pendingOperations--;
      this.syncAvailability();
    });
  }

  async refresh() {
    if (this.stateBusy) return;
    try {
      await this.startStateMutation(async () => {
        const next = await this.api('/api/appearance');
        this.applyServerState(next);
      });
    } catch (error) {
      this.toast(`无法读取外观设置：${error.message}`, 'error');
    }
  }

  async patchAppearance(patch) {
    const next = await this.api('/api/appearance', { method: 'PATCH', json: patch });
    this.applyServerState(next);
    return next;
  }

  async uploadImageBlob(blob) {
    const next = await this.api(CURRENT_BACKGROUND_URL, {
      method: 'PUT',
      headers: { 'Content-Type': blob.type || 'application/octet-stream' },
      body: blob,
    });
    this.applyServerState(next);
    return next;
  }

  /* ---------- appearance configuration ---------- */

  async onModeChange() {
    if (!this.state || this.stateBusy) return;
    const select = element('settingBackground');
    const mode = select.value;
    if (mode === 'image' && !this.state.current) {
      this.toast('尚未保存可用于背景的图片', 'error');
      this.render();
      return;
    }
    if (mode === 'carousel' && !this.state.api.url) {
      this.toast('请先保存有效的 API 地址再开启轮播', 'error');
      this.render();
      return;
    }
    if (mode === this.state.mode) return;
    try {
      await this.startStateMutation(() => this.patchAppearance({ mode }));
      this.setHeaderStatus('已自动保存');
    } catch (error) {
      this.toast(`保存背景模式失败：${error.message}`, 'error');
      this.render();
    }
  }

  onApiInput() {
    const input = element('settingApiUrl');
    if (!input || !this.state) return;
    this.apiInputRevision++;
    this.apiDirty = input.value.trim() !== this.state.api.url;
    this.apiStatusOverride = '';
    this.syncAvailability();
  }

  async saveApiUrl() {
    if (!this.state || this.stateBusy) return;
    const input = element('settingApiUrl');
    const value = input.value.trim();
    if (value && !isHttpsAddress(value)) {
      this.toast('API 地址必须是有效的 HTTPS 地址', 'error');
      return;
    }
    if (!value && this.state.mode === 'carousel') {
      this.toast('请先把背景切换为其他类型，再清空 API 地址', 'error');
      return;
    }
    const revision = this.apiInputRevision;
    try {
      await this.startStateMutation(async () => {
        const next = await this.api('/api/appearance', { method: 'PATCH', json: { apiUrl: value } });
        if (revision === this.apiInputRevision) {
          this.apiDirty = false;
          this.apiStatusOverride = '';
        }
        this.applyServerState(next);
      });
      this.setHeaderStatus('API 地址已保存');
    } catch (error) {
      this.toast(`保存 API 地址失败：${error.message}`, 'error');
      this.render();
    }
  }

  async saveCarouselInterval() {
    if (!this.state || this.stateBusy) return;
    const input = element('settingApiInterval');
    const value = Number(input.value);
    if (!Number.isInteger(value) || value < 15 || value > 600) {
      this.toast('轮播间隔必须是 15–600 之间的整数', 'error');
      input.value = String(this.state.api.intervalSeconds);
      this.render();
      return;
    }
    if (value === this.state.api.intervalSeconds) return;
    try {
      await this.startStateMutation(() => this.patchAppearance({ intervalSeconds: value }));
      this.setHeaderStatus('已自动保存');
    } catch (error) {
      this.toast(`保存轮播间隔失败：${error.message}`, 'error');
      input.value = String(this.state.api.intervalSeconds);
      this.render();
    }
  }

  async saveCarouselAutoplay() {
    if (!this.state || this.stateBusy) return;
    const value = element('settingApiAutoplay').checked;
    if (value === Boolean(this.state.api.autoplay)) return;
    try {
      await this.startStateMutation(() => this.patchAppearance({ autoplay: value }));
      this.setHeaderStatus('已自动保存');
    } catch (error) {
      this.toast(`保存轮播设置失败：${error.message}`, 'error');
      this.render();
    }
  }

  /* ---------- API single-image candidates ---------- */

  async fetchCandidate() {
    if (!this.state || this.stateBusy || this.candidateBusy) return;
    if (!this.canFetchCandidate()) {
      this.toast(this.state.api.url ? '请先保存 API 地址' : '请先配置 API 地址', 'error');
      return;
    }
    const requestId = ++this.candidateRequestId;
    const controller = new AbortController();
    this.candidateBusy = true;
    this.candidateAbort = controller;
    this.apiStatusOverride = '';
    this.syncAvailability();
    try {
      const blob = await this.apiBlob(API_FETCH_URL, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
        signal: controller.signal,
      });
      if (requestId !== this.candidateRequestId) return;
      const thumbnail = await makeThumbnail(blob);
      if (requestId !== this.candidateRequestId) return;
      const objectURL = URL.createObjectURL(blob);
      const thumbURL = thumbnail ? URL.createObjectURL(thumbnail) : objectURL;
      this.candidates.unshift({ id: ++this.candidateSequence, blob, objectURL, thumbURL });
      this.candidateIndex = 0;
      while (this.candidates.length > MAX_CANDIDATES) this.revokeCandidate(this.candidates.pop());
      this.apiStatusOverride = '';
    } catch (error) {
      if (requestId !== this.candidateRequestId || error.name === 'AbortError') return;
      this.apiStatusOverride = `获取失败：${error.message}`;
      this.toast(`获取背景图片失败：${error.message}`, 'error');
    } finally {
      if (requestId === this.candidateRequestId) {
        this.candidateBusy = false;
        this.candidateAbort = null;
        this.renderCandidates();
        this.syncAvailability();
      }
    }
  }

  revokeCandidate(candidate) {
    if (!candidate) return;
    URL.revokeObjectURL(candidate.objectURL);
    if (candidate.thumbURL && candidate.thumbURL !== candidate.objectURL) URL.revokeObjectURL(candidate.thumbURL);
  }

  clearCandidates({ render = true } = {}) {
    this.candidateRequestId++;
    if (this.candidateAbort) {
      this.candidateAbort.abort();
      this.candidateAbort = null;
    }
    this.candidateBusy = false;
    for (const candidate of this.candidates) this.revokeCandidate(candidate);
    this.candidates = [];
    this.candidateIndex = 0;
    this.apiStatusOverride = '';
    if (render) {
      this.renderCandidates();
      this.syncAvailability();
    }
  }

  renderCandidates() {
    const strip = element('settingApiCandidates');
    const preview = element('settingApiPreview');
    const image = element('settingApiPreviewImage');
    const meta = element('settingApiPreviewMeta');
    if (!strip || !preview || !image || !meta) return;
    strip.replaceChildren();
    if (!this.candidates.length) {
      preview.classList.add('hidden');
      image.removeAttribute('src');
      meta.textContent = '';
      this.syncAvailability();
      return;
    }
    if (this.candidateIndex < 0 || this.candidateIndex >= this.candidates.length) this.candidateIndex = 0;
    this.candidates.forEach((candidate, index) => {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = `appearance-candidate-thumb${index === this.candidateIndex ? ' active' : ''}`;
      button.title = `候选 ${index + 1}`;
      button.setAttribute('aria-label', `查看候选背景 ${index + 1}`);
      const thumb = document.createElement('img');
      thumb.alt = '';
      thumb.src = candidate.thumbURL;
      button.append(thumb);
      button.addEventListener('click', () => {
        if (this.stateBusy || this.candidateBusy) return;
        this.candidateIndex = index;
        this.renderCandidates();
      });
      strip.append(button);
    });
    const selected = this.candidates[this.candidateIndex];
    image.src = selected.objectURL;
    image.alt = `候选背景 ${this.candidateIndex + 1}`;
    meta.textContent = `第 ${this.candidateIndex + 1} / ${this.candidates.length} 张候选 · 尚未应用`;
    preview.classList.remove('hidden');
    this.syncAvailability();
  }

  async useCandidate() {
    if (!this.state || this.stateBusy || this.candidateBusy || !this.candidates.length) return;
    const candidate = this.candidates[this.candidateIndex];
    if (!candidate) return;
    try {
      await this.startStateMutation(async () => {
        await this.uploadImageBlob(candidate.blob);
      });
      this.clearCandidates();
      this.toast(this.state.historyEnabled ? '已应用并保存背景图片' : '已应用背景图片；历史功能已关闭，仅保存当前背景', 'success');
    } catch (error) {
      this.toast(`应用背景图片失败：${error.message}`, 'error');
    }
  }

  discardCandidates() {
    if (!this.candidates.length) return;
    this.clearCandidates();
    this.toast('已放弃候选背景', 'info');
  }

  /* ---------- local files and brand icons ---------- */

  validateImageFile(file, maxBytes, label) {
    if (!file) return false;
    if (file.type && !ALLOWED_IMAGE_TYPES.has(file.type)) {
      this.toast(`${label}仅支持 PNG、JPEG 或 WebP`, 'error');
      return false;
    }
    if (file.size > maxBytes) {
      const mib = Math.round(maxBytes / (1024 * 1024));
      this.toast(`${label}不能超过 ${mib} MiB`, 'error');
      return false;
    }
    return true;
  }

  async onBackgroundFile(event) {
    const input = event.target;
    const file = input.files?.[0];
    input.value = '';
    if (!file || !this.state || this.stateBusy) return;
    if (!this.validateImageFile(file, this.state.limits.backgroundBytes, '背景图片')) return;
    try {
      await this.startStateMutation(async () => {
        await this.uploadImageBlob(file);
      });
      this.toast('背景图片已应用', 'success');
    } catch (error) {
      this.toast(`上传背景图片失败：${error.message}`, 'error');
    }
  }

  async onBrandFile(event, slot) {
    const input = event.target;
    const file = input.files?.[0];
    input.value = '';
    if (!file || !this.state || this.stateBusy) return;
    if (!this.validateImageFile(file, this.state.limits.brandBytes, '品牌图片')) return;
    const label = slot === 'site-logo' ? '网站图标' : 'G 图标';
    try {
      await this.startStateMutation(async () => {
        const next = await this.api(`/api/appearance/branding/${slot}`, {
          method: 'PUT',
          headers: { 'Content-Type': file.type || 'application/octet-stream' },
          body: file,
        });
        this.applyServerState(next);
      });
      this.toast(`${label}已更新`, 'success');
    } catch (error) {
      this.toast(`更新${label}失败：${error.message}`, 'error');
    }
  }

  async removeBrand(slot) {
    if (!this.state || this.stateBusy) return;
    if (!this.state.branding[slot === 'site-logo' ? 'siteLogo' : 'appIcon']) return;
    try {
      await this.startStateMutation(async () => {
        const next = await this.api(`/api/appearance/branding/${slot}`, { method: 'DELETE' });
        this.applyServerState(next);
      });
      this.toast(slot === 'site-logo' ? '网站图标已恢复默认' : 'G 图标已恢复默认', 'success');
    } catch (error) {
      this.toast(`恢复默认失败：${error.message}`, 'error');
    }
  }

  /* ---------- history ---------- */

  async onHistoryToggle() {
    if (!this.state || this.stateBusy) return;
    const checkbox = element('settingHistoryEnabled');
    const enabled = checkbox.checked;
    if (enabled === this.state.historyEnabled) return;
    if (!enabled && this.state.history.length) {
      const confirmed = await this.confirmAction('关闭历史背景', `关闭后会删除已保存的 ${this.state.history.length} 张历史图片；当前背景不受影响，重新开启也不会恢复这些历史图片。`, '关闭并清空', true);
      if (!confirmed) {
        checkbox.checked = true;
        return;
      }
    }
    if (enabled !== this.state.historyEnabled) {
      try {
        await this.startStateMutation(() => this.patchAppearance({ historyEnabled: enabled }));
        this.toast(enabled ? '历史背景已开启' : '历史背景已关闭', 'success');
      } catch (error) {
        this.toast(`更新历史设置失败：${error.message}`, 'error');
        this.render();
      }
    }
  }

  async onHistoryClick(event) {
    if (!this.state || this.historyActionBusy) return;
    const button = event.target.closest('button[data-history-action]');
    if (!button) return;
    const id = button.dataset.historyId;
    const action = button.dataset.historyAction;
    if (!id) return;
    this.historyActionBusy = true;
    this.syncAvailability();
    try {
      if (action === 'apply') {
        await this.startStateMutation(async () => {
          const next = await this.api(`/api/appearance/backgrounds/history/${encodeURIComponent(id)}/apply`, { method: 'POST', json: {} });
          this.applyServerState(next);
        });
        this.toast('已设为当前背景', 'success');
      } else if (action === 'delete') {
        await this.startStateMutation(async () => {
          const next = await this.api(`/api/appearance/backgrounds/history/${encodeURIComponent(id)}`, { method: 'DELETE' });
          this.applyServerState(next);
        });
      }
    } catch (error) {
      this.toast(`${action === 'apply' ? '应用' : '移除'}历史背景失败：${error.message}`, 'error');
    } finally {
      this.historyActionBusy = false;
      this.syncAvailability();
    }
  }

  clearHistoryThumbnails() {
    for (const url of this.historyObjectURLs) URL.revokeObjectURL(url);
    this.historyObjectURLs = [];
  }

  renderHistory() {
    const state = this.state;
    const list = element('settingHistoryList');
    const empty = element('settingHistoryEmpty');
    const count = element('settingHistoryCount');
    const toggle = element('settingHistoryEnabled');
    if (!state || !list || !empty || !count || !toggle) return;
    toggle.checked = state.historyEnabled;
    count.textContent = state.historyEnabled ? `${state.history.length} / ${state.limits.history}` : '已关闭';
    const key = `${state.historyEnabled}|${state.current?.id || ''}|${(state.history || []).map(item => item.id).join(',')}`;
    if (key === this.historyKey) return;
    this.historyKey = key;
    this.historyToken++;
    this.historyLoadedToken = 0;
    this.historyLoadingToken = 0;
    this.clearHistoryThumbnails();
    this.historyEntries = [];
    list.replaceChildren();
    if (!state.historyEnabled) {
      empty.textContent = '历史背景功能已关闭，当前背景仍会保留。';
      empty.classList.remove('hidden');
      list.classList.add('hidden');
      return;
    }
    if (!state.history.length) {
      empty.textContent = '暂无历史背景';
      empty.classList.remove('hidden');
      list.classList.add('hidden');
      return;
    }
    empty.classList.add('hidden');
    list.classList.remove('hidden');
    for (const item of state.history) {
      const wrapper = document.createElement('div');
      wrapper.className = 'appearance-history-item';
      const imageButton = document.createElement('button');
      imageButton.type = 'button';
      imageButton.className = 'appearance-history-image';
      imageButton.dataset.historyAction = 'apply';
      imageButton.dataset.historyId = item.id;
      imageButton.setAttribute('aria-label', '使用这张历史背景');
      const placeholder = document.createElement('span');
      placeholder.className = 'appearance-thumb-placeholder';
      placeholder.textContent = '…';
      const image = document.createElement('img');
      image.alt = '';
      image.loading = 'lazy';
      image.decoding = 'async';
      image.classList.add('hidden');
      imageButton.append(placeholder, image);
      const remove = document.createElement('button');
      remove.type = 'button';
      remove.className = 'mini-btn appearance-thumb-remove';
      remove.dataset.historyAction = 'delete';
      remove.dataset.historyId = item.id;
      remove.setAttribute('aria-label', '从历史移除');
      remove.textContent = '×';
      wrapper.append(imageButton, remove);
      if (state.current && state.current.id === item.id) {
        const badge = document.createElement('span');
        badge.className = 'appearance-current-badge';
        badge.textContent = '当前';
        wrapper.append(badge);
      }
      list.append(wrapper);
      const entry = { item, image, placeholder, buttons: [imageButton, remove] };
      this.historyEntries.push(entry);
    }
    this.scheduleHistoryThumbs();
  }

  isAppearanceVisible() {
    const dialog = element('settingsDialog');
    if (!dialog?.open) return false;
    const detail = element('settingsDetail');
    const section = document.querySelector('#settingsDetail section[data-category="appearance"]');
    if (!section || !detail) return false;
    return !section.classList.contains('hidden') && !detail.classList.contains('hidden');
  }

  scheduleHistoryThumbs() {
    if (!this.isAppearanceVisible() || !this.state?.historyEnabled || !this.state.history.length) return;
    if (this.historyLoadedToken === this.historyToken || this.historyLoadingToken === this.historyToken) return;
    setTimeout(() => { void this.loadHistoryThumbs().catch(() => {}); }, 0);
  }

  async loadHistoryThumbs() {
    const token = this.historyToken;
    if (this.historyLoadedToken === token || this.historyLoadingToken === token) return;
    if (!this.isAppearanceVisible()) return;
    this.historyLoadingToken = token;
    try {
      for (const entry of this.historyEntries) {
        if (token !== this.historyToken) return;
        if (!this.isAppearanceVisible()) return;
        try {
          const blob = await this.apiBlob(entry.item.url);
          if (token !== this.historyToken) return;
          const thumbnail = await makeThumbnail(blob, 320);
          if (token !== this.historyToken) return;
          const url = URL.createObjectURL(thumbnail || blob);
          this.historyObjectURLs.push(url);
          entry.image.src = url;
          entry.image.classList.remove('hidden');
          entry.placeholder.remove();
        } catch {
          if (token !== this.historyToken) return;
          entry.placeholder.textContent = '无法预览';
        }
      }
      if (token === this.historyToken) this.historyLoadedToken = token;
    } finally {
      if (this.historyLoadingToken === token) this.historyLoadingToken = 0;
    }
  }

  /* ---------- visual application ---------- */

  applyVisuals() {
    const state = this.state;
    if (!state) return;
    const visualKey = `${state.mode}|${state.current?.id || ''}|${state.api.url}`;
    const scheduleKey = `${state.api.intervalSeconds}|${Boolean(state.api.autoplay)}`;
    if (visualKey !== this.appliedVisualKey) {
      this.appliedVisualKey = visualKey;
      void this.applyBackground().catch(() => {});
    } else if (scheduleKey !== this.appliedScheduleKey) {
      this.syncCarouselTimer();
    }
    this.appliedScheduleKey = scheduleKey;
    void this.applyBranding().catch(() => {});
  }

  async applyBackground() {
    const token = ++this.backgroundGeneration;
    this.stopCarousel();
    this.backgroundErrorNotified = false;
    const state = this.state;
    if (!state) return;
    if (state.mode === 'default' || state.mode === 'aurora' || state.mode === 'grid') {
      this.setBuiltinBackground(state.mode);
      return;
    }
    if (state.mode === 'image') {
      const loaded = await this.showStoredCurrent(token);
      if (!loaded && token === this.backgroundGeneration) this.setBuiltinBackground('default');
      return;
    }
    if (state.mode === 'carousel') {
      let hasFallback = false;
      if (state.current) hasFallback = await this.showStoredCurrent(token);
      if (token !== this.backgroundGeneration || this.state?.mode !== 'carousel') return;
      if (!hasFallback) this.setBuiltinBackground('default');
      this.startCarousel();
    }
  }

  async showStoredCurrent(token) {
    const state = this.state;
    if (!state?.current) return false;
    let objectURL = '';
    try {
      const blob = await this.apiBlob(state.current.url);
      if (token !== this.backgroundGeneration) return false;
      objectURL = URL.createObjectURL(blob);
      await decodeImageURL(objectURL);
      if (token !== this.backgroundGeneration) {
        URL.revokeObjectURL(objectURL);
        return false;
      }
      this.setBackgroundImageURL(objectURL);
      return true;
    } catch (error) {
      if (objectURL) URL.revokeObjectURL(objectURL);
      if (token !== this.backgroundGeneration) return false;
      if (!this.backgroundErrorNotified) {
        this.backgroundErrorNotified = true;
        this.toast(`读取背景图片失败：${error.message}`, 'error');
      }
      return false;
    }
  }

  setBuiltinBackground(mode) {
    const background = BUILTIN_BACKGROUNDS[mode] || BUILTIN_BACKGROUNDS.default;
    document.body.style.setProperty('--gofile-bg-image', background.image);
    document.body.style.backgroundSize = background.size;
    if (this.activeBackgroundURL) {
      URL.revokeObjectURL(this.activeBackgroundURL);
      this.activeBackgroundURL = '';
    }
  }

  setBackgroundImageURL(objectURL) {
    const previous = this.activeBackgroundURL;
    document.body.style.setProperty('--gofile-bg-image', `url("${objectURL}")`);
    document.body.style.backgroundSize = 'cover';
    this.activeBackgroundURL = objectURL;
    if (previous && previous !== objectURL) URL.revokeObjectURL(previous);
  }

  /* ---------- carousel ---------- */

  startCarousel() {
    const carousel = this.carousel;
    carousel.gen++;
    carousel.active = true;
    carousel.errorNotified = false;
    carousel.current = null;
    carousel.controller = new AbortController();
    this.fillCarouselQueue(carousel.gen);
    this.queueCarouselStep(carousel.gen);
    this.syncAvailability();
  }

  stopCarousel() {
    const carousel = this.carousel;
    carousel.gen++;
    carousel.active = false;
    carousel.running = false;
    if (carousel.controller) {
      carousel.controller.abort();
      carousel.controller = null;
    }
    if (carousel.timer) {
      clearTimeout(carousel.timer);
      carousel.timer = null;
    }
    for (const item of carousel.queue) URL.revokeObjectURL(item.url);
    carousel.queue = [];
    carousel.pending = 0;
    carousel.current = null;
    this.wakeCarouselWaiters();
  }

  wakeCarouselWaiters() {
    const waiters = this.carousel.waiters.splice(0);
    for (const resolve of waiters) resolve();
  }

  fillCarouselQueue(gen) {
    const carousel = this.carousel;
    const signal = carousel.controller?.signal;
    while (carousel.active && gen === carousel.gen && carousel.queue.length + carousel.pending < 2) {
      carousel.pending++;
      this.apiBlob(API_FETCH_URL, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
        signal,
      }).then(blob => {
        if (!carousel.active || gen !== carousel.gen) return;
        carousel.pending--;
        carousel.queue.push({ url: URL.createObjectURL(blob), blob });
        this.wakeCarouselWaiters();
      }).catch(() => {
        if (!carousel.active || gen !== carousel.gen) return;
        carousel.pending--;
        this.wakeCarouselWaiters();
      });
    }
  }

  async runCarouselStep(gen) {
    const carousel = this.carousel;
    if (!carousel.active || gen !== carousel.gen || carousel.running) return;
    carousel.running = true;
    if (carousel.timer) {
      clearTimeout(carousel.timer);
      carousel.timer = null;
    }
    let item = null;
    let displayed = false;
    try {
      this.fillCarouselQueue(gen);
      while (carousel.active && gen === carousel.gen) {
        if (carousel.queue.length) {
          item = carousel.queue.shift();
          break;
        }
        if (carousel.pending === 0) break;
        await new Promise(resolve => carousel.waiters.push(resolve));
      }
      if (!carousel.active || gen !== carousel.gen) {
        if (item) URL.revokeObjectURL(item.url);
        return;
      }
      if (!item) {
        this.reportCarouselFailure();
      } else {
        let decoded = false;
        try {
          await decodeImageURL(item.url);
          decoded = true;
        } catch {
          URL.revokeObjectURL(item.url);
        }
        if (!carousel.active || gen !== carousel.gen) {
          if (decoded) URL.revokeObjectURL(item.url);
          return;
        }
        if (!decoded) {
          this.reportCarouselFailure();
        } else {
          this.setBackgroundImageURL(item.url);
          carousel.current = item;
          carousel.errorNotified = false;
          displayed = true;
        }
      }
    } finally {
      if (gen === carousel.gen) carousel.running = false;
    }
    if (!carousel.active || gen !== carousel.gen) return;
    if (displayed) this.fillCarouselQueue(gen);
    this.scheduleCarousel(gen);
    this.syncAvailability();
  }

  scheduleCarousel(gen) {
    const carousel = this.carousel;
    if (!carousel.active || gen !== carousel.gen) return;
    if (carousel.timer) {
      clearTimeout(carousel.timer);
      carousel.timer = null;
    }
    const state = this.state;
    if (!state || state.mode !== 'carousel' || !state.api.autoplay || document.hidden || carousel.running) return;
    carousel.timer = setTimeout(() => {
      carousel.timer = null;
      this.queueCarouselStep(gen);
    }, Math.max(1, state.api.intervalSeconds) * 1000);
  }

  syncCarouselTimer() {
    const carousel = this.carousel;
    if (carousel.timer) {
      clearTimeout(carousel.timer);
      carousel.timer = null;
    }
    if (!carousel.active) return;
    if (this.state?.mode === 'carousel' && this.state.api.autoplay && !document.hidden && !carousel.running) {
      this.scheduleCarousel(carousel.gen);
    }
  }

  onVisibilityChange() {
    this.syncCarouselTimer();
  }

  queueCarouselStep(gen) {
    this.runCarouselStep(gen).catch(() => {
      const carousel = this.carousel;
      if (gen !== carousel.gen) return;
      carousel.running = false;
      this.reportCarouselFailure();
      if (carousel.active) this.scheduleCarousel(gen);
    });
  }

  reportCarouselFailure() {
    const carousel = this.carousel;
    if (!carousel.errorNotified) {
      carousel.errorNotified = true;
      this.toast('无法获取下一张轮播图，将保留当前背景并稍后重试', 'error');
    }
  }

  manualCarouselNext() {
    const carousel = this.carousel;
    if (!carousel.active || this.stateBusy) return;
    if (carousel.timer) {
      clearTimeout(carousel.timer);
      carousel.timer = null;
    }
    this.queueCarouselStep(carousel.gen);
  }

  async pinCarouselSlide() {
    if (!this.state || this.stateBusy || !this.carousel.current) return;
    const slide = this.carousel.current;
    try {
      await this.startStateMutation(async () => {
        await this.uploadImageBlob(slide.blob);
      });
      this.toast('已固定当前轮播图', 'success');
    } catch (error) {
      this.toast(`固定轮播图失败：${error.message}`, 'error');
    }
  }

  /* ---------- branding ---------- */

  applyFavicon(url, contentType) {
    const link = element('siteFavicon');
    if (!link) return;
    link.href = url || DEFAULT_FAVICON;
    link.type = url ? contentType || 'image/png' : 'image/svg+xml';
  }

  applyBrandMark(node, url) {
    if (!node) return;
    if (!url) {
      node.classList.remove('has-custom');
      node.replaceChildren(document.createTextNode('G'));
      return;
    }
    node.classList.add('has-custom');
    let image = node.querySelector('img');
    if (!image) {
      image = document.createElement('img');
      image.alt = '';
    }
    image.src = url;
    if (image.parentElement !== node) node.replaceChildren(image);
  }

  async applyBranding() {
    const state = this.state;
    if (!state) return;
    const site = state.branding.siteLogo;
    const icon = state.branding.appIcon;
    const signature = `${site?.id || '-'}|${icon?.id || '-'}`;
    if (signature === this.brandingSignature) return;
    this.brandingSignature = signature;
    const token = ++this.brandingGeneration;
    const siteLoad = site ? this.apiBlob(site.url).then(blob => ({ ok: true, blob }), error => ({ ok: false, error })) : Promise.resolve({ ok: true, blob: null });
    const iconLoad = icon ? this.apiBlob(icon.url).then(blob => ({ ok: true, blob }), error => ({ ok: false, error })) : Promise.resolve({ ok: true, blob: null });
    const [siteResult, iconResult] = await Promise.all([siteLoad, iconLoad]);
    if (token !== this.brandingGeneration) return;
    let siteURL = '';
    let iconURL = '';
    let failed = false;
    try {
      if (site) {
        if (siteResult.ok) {
          const candidate = URL.createObjectURL(siteResult.blob);
          try {
            await decodeImageURL(candidate);
            siteURL = candidate;
          } catch {
            URL.revokeObjectURL(candidate);
            failed = true;
          }
        } else {
          failed = true;
        }
      }
      if (icon) {
        if (iconResult.ok) {
          const candidate = URL.createObjectURL(iconResult.blob);
          try {
            await decodeImageURL(candidate);
            iconURL = candidate;
          } catch {
            URL.revokeObjectURL(candidate);
            failed = true;
          }
        } else {
          failed = true;
        }
      }
      if (token !== this.brandingGeneration) {
        if (siteURL) URL.revokeObjectURL(siteURL);
        if (iconURL) URL.revokeObjectURL(iconURL);
        return;
      }
      const oldSite = this.brandAssetURLs.siteLogo;
      const oldIcon = this.brandAssetURLs.appIcon;
      this.brandAssetURLs = { siteLogo: siteURL, appIcon: iconURL };
      this.applyFavicon(siteURL, site?.contentType);
      this.applyBrandMark(element('brandMark'), iconURL);
      this.applyBrandMark(element('settingAppIconPreview'), iconURL);
      const preview = element('settingSiteLogoPreview');
      if (preview) preview.src = siteURL || DEFAULT_FAVICON;
      if (oldSite && oldSite !== siteURL) URL.revokeObjectURL(oldSite);
      if (oldIcon && oldIcon !== iconURL) URL.revokeObjectURL(oldIcon);
      if (failed) {
        this.brandingSignature = '';
        this.syncAvailability();
        this.toast('读取自定义品牌图标失败，已显示默认图标', 'error');
      }
    } catch (error) {
      if (siteURL) URL.revokeObjectURL(siteURL);
      if (iconURL) URL.revokeObjectURL(iconURL);
      if (token === this.brandingGeneration) {
        this.brandingSignature = '';
        this.toast('应用品牌图标失败，已显示默认图标', 'error');
      }
    } finally {
      this.syncAvailability();
    }
  }

  /* ---------- reset and cleanup ---------- */

  async reset() {
    await this.startStateMutation(async () => {
      const next = await this.api('/api/appearance/reset', { method: 'POST', json: {} });
      this.local = { ...LOCAL_DEFAULTS };
      this.saveLocalPreferences();
      this.applyLocalEffects();
      this.syncLocalControls();
      this.apiDirty = false;
      this.apiInputRevision++;
      this.apiStatusOverride = '';
      this.applyServerState(next);
      this.clearCandidates();
    });
  }

  cleanupObjectURLs() {
    // 停止轮播和计时，并释放所有本页创建的图片 URL。
    this.carousel.gen++;
    this.carousel.active = false;
    if (this.carousel.controller) {
      this.carousel.controller.abort();
      this.carousel.controller = null;
    }
    if (this.carousel.timer) {
      clearTimeout(this.carousel.timer);
      this.carousel.timer = null;
    }
    for (const item of this.carousel.queue) URL.revokeObjectURL(item.url);
    this.carousel.queue = [];
    this.wakeCarouselWaiters();
    if (this.activeBackgroundURL) {
      URL.revokeObjectURL(this.activeBackgroundURL);
      this.activeBackgroundURL = '';
    }
    for (const candidate of this.candidates) this.revokeCandidate(candidate);
    this.candidates = [];
    this.clearHistoryThumbnails();
    if (this.brandAssetURLs.siteLogo) URL.revokeObjectURL(this.brandAssetURLs.siteLogo);
    if (this.brandAssetURLs.appIcon) URL.revokeObjectURL(this.brandAssetURLs.appIcon);
    this.brandAssetURLs = { siteLogo: '', appIcon: '' };
    this.brandingGeneration++;
  }
}
