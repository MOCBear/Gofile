const SERVER_DEFAULTS = { mysqlEnabled: true, mysqlWrites: true, analysisEnabled: true, queryHistory: false, pageSize: 100, queryTimeoutSeconds: 30, maxConnections: 4, analysisSampleSize: 5000, fullSubscriptionCore: false, keyringEnabled: true };
const CATEGORY_TITLES = { appearance: '外观', network: '网络功能', enhanced: '增强功能', security: '凭据与安全', about: '关于' };
const LICENSE_CHANGE_TIME = Date.parse('2030-12-15T00:00:00+08:00');

export function licenseInfo(now = new Date()) {
  if (now.getTime() >= LICENSE_CHANGE_TIME) {
    return { text: 'Apache-2.0', title: 'Apache License 2.0 开源许可', href: 'https://www.apache.org/licenses/LICENSE-2.0' };
  }
  return { text: 'BSL-1.1', title: '非商业免费，商业授权付费；2030-12-15 转 Apache-2.0', href: 'https://github.com/MOCBear/Gofile/blob/main/LICENSE' };
}

export class SettingsManager {
  constructor({ api, toast, confirmAction, onMySQLChange, onOpenOnboarding, appearance }) {
    this.api = api;
    this.toast = toast;
    this.confirmAction = confirmAction;
    this.onMySQLChange = onMySQLChange;
    this.onOpenOnboarding = onOpenOnboarding;
    this.appearance = appearance;
    this.values = { ...SERVER_DEFAULTS };
    this.coreInstalled = false;
    this.saveTimer = null;
    this.saveRunning = false;
    this.saveQueued = false;
    this.changeSequence = 0;
    this.resetting = false;
    this.currentCategory = '';
    this.licenseTimer = setInterval(() => this.updateLicenseInfo(), 60000);
  }

  async init() {
    this.bind();
    await this.load();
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
    for (const id of ['settingMySQLEnabled', 'settingMySQLWrites', 'settingAnalysis', 'settingQueryHistory', 'settingPageSize', 'settingQueryTimeout', 'settingMaxConnections', 'settingAnalysisSample', 'settingFullSubscriptionCore', 'settingKeyringEnabled']) {
      for (const eventName of ['input', 'change']) document.querySelector(`#${id}`).addEventListener(eventName, () => this.queueSave());
    }
  }

  open() {
    if (!this.saveRunning && !this.saveTimer && !this.saveQueued) this.populate();
    this.showCategories();
    this.loadCoreStatus();
    this.appearance?.refresh();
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
    this.updateLicenseInfo();
  }

  updateLicenseInfo() {
    const link = document.querySelector('#licenseLink');
    if (!link) return;
    const info = licenseInfo();
    link.textContent = info.text;
    link.title = info.title;
    link.href = info.href;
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
    const confirmed = await this.confirmAction('恢复默认设置', '将恢复服务端设置和界面默认值，并移除当前背景、自定义网站图标与应用内 G 图标。历史背景图片及其开关会保留；保存的远程位置与钥匙串凭据不会删除。此操作会立即生效。', '恢复默认', true);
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
      await this.appearance?.reset();
      this.populate();
      this.showCategories();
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
}
