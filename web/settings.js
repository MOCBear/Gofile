const SERVER_DEFAULTS = { mysqlEnabled: true, mysqlWrites: true, analysisEnabled: true, queryHistory: false, pageSize: 100, queryTimeoutSeconds: 30, maxConnections: 4, analysisSampleSize: 5000, fullSubscriptionCore: false, keyringEnabled: true };
const LOCAL_DEFAULTS = { theme: 'system', background: 'default', opacity: .75, blur: 0, reduceMotion: false };
const CATEGORY_TITLES = { appearance: '外观', network: '网络功能', enhanced: '增强功能', security: '凭据与安全', about: '关于' };

function database() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open('gofile-preferences', 1);
    request.onupgradeneeded = () => request.result.createObjectStore('background');
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

async function readBackground() {
  const db = await database();
  return new Promise((resolve, reject) => {
    const request = db.transaction('background').objectStore('background').get('image');
    request.onsuccess = () => resolve(request.result || '');
    request.onerror = () => reject(request.error);
  });
}

async function writeBackground(value) {
  const db = await database();
  return new Promise((resolve, reject) => {
    const request = db.transaction('background', 'readwrite').objectStore('background').put(value, 'image');
    request.onsuccess = () => resolve();
    request.onerror = () => reject(request.error);
  });
}

export class SettingsManager {
  constructor({ api, toast, confirmAction, onMySQLChange, onOpenOnboarding }) {
    this.api = api;
    this.toast = toast;
    this.confirmAction = confirmAction;
    this.onMySQLChange = onMySQLChange;
    this.onOpenOnboarding = onOpenOnboarding;
    this.values = { ...SERVER_DEFAULTS };
    this.local = { ...LOCAL_DEFAULTS };
    this.customImage = '';
    this.coreInstalled = false;
    this.saveTimer = null;
    this.saveRunning = false;
    this.saveQueued = false;
    this.changeSequence = 0;
    this.resetting = false;
    this.currentCategory = '';
  }

  async init() {
    try { this.local = { ...this.local, ...JSON.parse(localStorage.getItem('gofile-preferences') || '{}') }; } catch {}
    try { this.customImage = await readBackground(); } catch {}
    this.bind();
    await this.load();
    await this.applyLocal();
  }

  async load() {
    try { this.values = await this.api('/api/settings'); this.populate(); this.onMySQLChange?.(this.values); }
    catch (error) { this.toast(error.message, 'error'); }
    await this.loadCoreStatus();
  }

  async loadCoreStatus() {
    const status = document.querySelector('#settingCoreStatus');
    try {
      const core = await this.api('/api/downloads/core');
      this.coreInstalled = core.installed;
      status.textContent = core.installed
        ? `已安装 Mihomo ${core.version}；仅选中高级节点的任务会启动独立回环代理，不修改系统路由。`
        : `尚未安装 Mihomo ${core.version}；启用后会自动下载并校验 SHA256，可能超过 40 MiB。`;
    } catch (error) {
      this.coreInstalled = false;
      status.textContent = `无法获取核心状态：${error.message}`;
    }
  }

  bind() {
    document.querySelector('#settingsButton').addEventListener('click', () => this.open());
    document.querySelector('#closeSettings').addEventListener('click', () => document.querySelector('#settingsDialog').close());
    document.querySelector('#settingsForm').addEventListener('submit', event => event.preventDefault());
    document.querySelector('#resetSettings').addEventListener('click', () => this.reset());
    document.querySelector('#settingsBack').addEventListener('click', () => this.showCategories());
    document.querySelector('#openOnboarding').addEventListener('click', () => this.onOpenOnboarding?.());
    document.querySelectorAll('.settings-category').forEach(button => button.addEventListener('click', () => this.showCategory(button.dataset.category)));
    document.querySelector('#settingBackgroundFile').addEventListener('change', event => this.selectImage(event.target.files[0]));
    for (const id of ['settingTheme', 'settingBackground', 'settingBackgroundOpacity', 'settingBackgroundBlur', 'settingReduceMotion']) {
      for (const eventName of ['input', 'change']) document.querySelector(`#${id}`).addEventListener(eventName, () => this.preview());
    }
    for (const id of ['settingMySQLEnabled', 'settingMySQLWrites', 'settingAnalysis', 'settingQueryHistory', 'settingPageSize', 'settingQueryTimeout', 'settingMaxConnections', 'settingAnalysisSample', 'settingFullSubscriptionCore', 'settingKeyringEnabled']) {
      for (const eventName of ['input', 'change']) document.querySelector(`#${id}`).addEventListener(eventName, () => this.queueSave());
    }
  }

  open() {
    if (!this.saveRunning && !this.saveTimer && !this.saveQueued) this.populate();
    this.showCategories();
    this.loadCoreStatus();
    document.querySelector('#settingsDialog').showModal();
  }

  showCategories() {
    this.currentCategory = '';
    document.querySelector('#settingsOverview').classList.remove('hidden');
    document.querySelector('#settingsDetail').classList.add('hidden');
    document.querySelectorAll('#settingsDetail section').forEach(section => section.classList.add('hidden'));
    document.querySelector('#settingsDialog .modal-header h2').textContent = '设置';
    document.querySelector('#settingsDialog .modal-body').scrollTop = 0;
  }

  showCategory(category) {
    if (!CATEGORY_TITLES[category]) return;
    this.currentCategory = category;
    document.querySelector('#settingsOverview').classList.add('hidden');
    document.querySelector('#settingsDetail').classList.remove('hidden');
    document.querySelectorAll('#settingsDetail section').forEach(section => section.classList.toggle('hidden', section.dataset.category !== category));
    document.querySelector('#settingsDialog .modal-header h2').textContent = `设置 / ${CATEGORY_TITLES[category]}`;
    document.querySelector('#settingsDialog .modal-body').scrollTop = 0;
  }

  populate() {
    const value = this.values;
    document.querySelector('#settingMySQLEnabled').checked = value.mysqlEnabled;
    document.querySelector('#settingMySQLWrites').checked = value.mysqlWrites;
    document.querySelector('#settingAnalysis').checked = value.analysisEnabled;
    document.querySelector('#settingQueryHistory').checked = value.queryHistory;
    document.querySelector('#settingPageSize').value = value.pageSize;
    document.querySelector('#settingQueryTimeout').value = value.queryTimeoutSeconds;
    document.querySelector('#settingMaxConnections').value = value.maxConnections;
    document.querySelector('#settingAnalysisSample').value = value.analysisSampleSize;
    document.querySelector('#settingFullSubscriptionCore').checked = value.fullSubscriptionCore;
    document.querySelector('#settingKeyringEnabled').checked = value.keyringEnabled;
    document.querySelector('#settingTheme').value = this.local.theme;
    document.querySelector('#settingBackground').value = this.local.background;
    document.querySelector('#settingBackgroundOpacity').value = this.local.opacity;
    document.querySelector('#settingBackgroundBlur').value = this.local.blur;
    document.querySelector('#settingReduceMotion').checked = this.local.reduceMotion;
  }

  readMySQLForm() {
    return {
      mysqlEnabled: document.querySelector('#settingMySQLEnabled').checked,
      mysqlWrites: document.querySelector('#settingMySQLWrites').checked,
      analysisEnabled: document.querySelector('#settingAnalysis').checked,
      queryHistory: document.querySelector('#settingQueryHistory').checked,
      pageSize: Number(document.querySelector('#settingPageSize').value),
      queryTimeoutSeconds: Number(document.querySelector('#settingQueryTimeout').value),
      maxConnections: Number(document.querySelector('#settingMaxConnections').value),
      analysisSampleSize: Number(document.querySelector('#settingAnalysisSample').value),
      fullSubscriptionCore: document.querySelector('#settingFullSubscriptionCore').checked,
      keyringEnabled: document.querySelector('#settingKeyringEnabled').checked,
    };
  }

  readLocalForm() {
    return {
      theme: document.querySelector('#settingTheme').value,
      background: document.querySelector('#settingBackground').value,
      opacity: Number(document.querySelector('#settingBackgroundOpacity').value),
      blur: Number(document.querySelector('#settingBackgroundBlur').value),
      reduceMotion: document.querySelector('#settingReduceMotion').checked,
    };
  }

  saveStatus(text, state = '') {
    const status = document.querySelector('#settingsSaveStatus');
    status.textContent = text;
    status.dataset.state = state;
  }

  queueSave() {
    if (this.resetting) return;
    this.changeSequence++;
    this.saveStatus('正在保存…', 'saving');
    clearTimeout(this.saveTimer);
    this.saveTimer = setTimeout(() => {
      this.saveTimer = null;
      this.flushSave();
    }, 350);
  }

  async flushSave() {
    if (this.resetting) return;
    if (this.saveRunning) { this.saveQueued = true; return; }
    const form = document.querySelector('#settingsForm');
    if (!form.checkValidity()) { this.saveStatus('请检查数值范围', 'error'); return; }
    this.saveRunning = true;
    this.saveQueued = false;
    const sequence = this.changeSequence;
    const values = this.readMySQLForm();
    try {
      if (values.fullSubscriptionCore && !this.coreInstalled) {
        document.querySelector('#settingCoreStatus').textContent = '正在下载并校验完整订阅核心…';
        await this.api('/api/downloads/core', { method: 'POST', json: {} });
        this.coreInstalled = true;
        await this.loadCoreStatus();
      }
      this.values = await this.api('/api/settings', { method: 'PUT', json: values });
      this.onMySQLChange?.(this.values);
      if (sequence === this.changeSequence) this.saveStatus('已自动保存');
    } catch (error) {
      this.saveStatus(`保存失败：${error.message}`, 'error');
      if (sequence === this.changeSequence) {
        document.querySelector('#settingFullSubscriptionCore').checked = this.values.fullSubscriptionCore;
        document.querySelector('#settingKeyringEnabled').checked = this.values.keyringEnabled;
      }
    } finally {
      this.saveRunning = false;
      if (this.saveQueued || sequence !== this.changeSequence) {
        this.saveQueued = false;
        this.flushSave();
      }
    }
  }

  async reset() {
    if (this.resetting) return;
    const confirmed = await this.confirmAction('恢复默认设置', '将恢复所有服务端和外观设置。保存的远程位置与钥匙串凭据不会删除，此操作会立即生效。', '恢复默认', true);
    if (!confirmed) return;
    this.resetting = true;
    this.changeSequence++;
    clearTimeout(this.saveTimer);
    this.saveTimer = null;
    const button = document.querySelector('#resetSettings');
    button.disabled = true;
    try {
      button.textContent = '正在等待保存完成…';
      while (this.saveRunning) await new Promise(resolve => setTimeout(resolve, 50));
      button.textContent = '正在恢复…';
      this.values = await this.api('/api/settings', { method: 'PUT', json: SERVER_DEFAULTS });
      this.local = { ...LOCAL_DEFAULTS };
      this.customImage = '';
      try { await writeBackground(''); } catch {}
      this.saveLocal();
      this.populate();
      this.showCategories();
      await this.applyLocal();
      this.onMySQLChange?.(this.values);
      this.saveStatus('已恢复默认设置');
      this.toast('已恢复默认设置', 'success');
    } catch (error) {
      this.saveStatus(`恢复失败：${error.message}`, 'error');
      this.toast(error.message, 'error');
    } finally {
      this.resetting = false;
      button.disabled = false;
      button.textContent = '恢复默认';
    }
  }

  preview() {
    this.local = this.readLocalForm();
    this.saveLocal();
    this.applyLocal();
  }

  saveLocal() { localStorage.setItem('gofile-preferences', JSON.stringify(this.local)); }

  async applyLocal() {
    const dark = this.local.theme === 'dark' || (this.local.theme === 'system' && matchMedia('(prefers-color-scheme: dark)').matches);
    document.documentElement.dataset.theme = dark ? 'dark' : 'light';
    document.querySelector('#themeToggle use')?.setAttribute('href', dark ? '#i-sun' : '#i-moon');
    document.body.dataset.reduceMotion = String(this.local.reduceMotion);
    document.body.style.setProperty('--gofile-bg-opacity', this.local.opacity);
    document.body.style.setProperty('--gofile-bg-blur', `${this.local.blur}px`);
    const backgrounds = {
      default: 'none',
      aurora: 'radial-gradient(circle at 15% 20%, rgba(91,91,214,.35), transparent 40%), radial-gradient(circle at 85% 75%, rgba(37,166,117,.2), transparent 42%)',
      grid: 'linear-gradient(rgba(91,91,214,.06) 1px, transparent 1px), linear-gradient(90deg, rgba(91,91,214,.06) 1px, transparent 1px)',
      custom: this.customImage ? `url("${this.customImage}")` : 'none',
    };
    document.body.style.setProperty('--gofile-bg-image', backgrounds[this.local.background] || 'none');
    document.body.style.backgroundSize = this.local.background === 'grid' ? '32px 32px' : 'cover';
  }

  cycleTheme() {
    const current = document.documentElement.dataset.theme;
    this.local.theme = current === 'dark' ? 'light' : 'dark';
    this.saveLocal();
    this.applyLocal();
  }

  async selectImage(file) {
    if (!file) return;
    if (!['image/png', 'image/jpeg', 'image/webp'].includes(file.type)) { this.toast('背景仅支持 PNG、JPEG 或 WebP', 'error'); return; }
    if (file.size > 5 * 1024 * 1024) { this.toast('背景图片不能超过 5 MiB', 'error'); return; }
    const data = await new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result);
      reader.onerror = () => reject(reader.error);
      reader.readAsDataURL(file);
    });
    this.customImage = data;
    await writeBackground(data);
    document.querySelector('#settingBackground').value = 'custom';
    this.local = this.readLocalForm();
    this.saveLocal();
    await this.applyLocal();
  }
}
