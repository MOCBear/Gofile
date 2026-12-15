function splitSQLStatements(sql) {
  const statements = [];
  let current = '', quote = '', lineComment = false, blockComment = false;
  for (let index = 0; index < sql.length; index++) {
    const char = sql[index], next = sql[index + 1];
    if (lineComment) {
      current += char;
      if (char === '\n') lineComment = false;
      continue;
    }
    if (blockComment) {
      current += char;
      if (char === '*' && next === '/') { current += next; index++; blockComment = false; }
      continue;
    }
    if (quote) {
      current += char;
      if (char === '\\' && quote !== '`') { current += next || ''; index++; continue; }
      if (char === quote && next === quote) { current += next; index++; continue; }
      if (char === quote) quote = '';
      continue;
    }
    if (char === '-' && next === '-') { current += char + next; index++; lineComment = true; continue; }
    if (char === '#') { current += char; lineComment = true; continue; }
    if (char === '/' && next === '*') { current += char + next; index++; blockComment = true; continue; }
    if (char === '\'' || char === '"' || char === '`') { current += char; quote = char; continue; }
    if (char === ';') {
      if (current.trim()) statements.push(current.trim());
      current = '';
      continue;
    }
    current += char;
  }
  if (current.trim()) statements.push(current.trim());
  return statements;
}
export { splitSQLStatements };

function params(values) { return new URLSearchParams(Object.entries(values).filter(([, value]) => value !== undefined && value !== null && value !== '')); }
function plainCell(value) {
  if (value === null || value === undefined) return null;
  if (typeof value === 'object') return value.text ?? (value.base64 ? `[二进制 ${value.base64.length} 字符]` : JSON.stringify(value));
  return String(value);
}
function csvCell(value) {
  let text = plainCell(value) ?? '';
  if (/^[\s\u0000-\u0020]*[=+\-@]/.test(text)) text = `'${text}`;
  return `"${text.replaceAll('"', '""')}"`;
}
export { csvCell };

export class DatabaseWorkspace {
  constructor({ api, node, icon, toast, confirmAction, openModal, refreshRemotes, getSettings }) {
    this.api = api; this.node = node; this.icon = icon; this.toast = toast;
    this.confirmAction = confirmAction; this.openModal = openModal;
    this.refreshRemotes = refreshRemotes; this.getSettings = getSettings;
    this.remote = null; this.databases = []; this.tables = {}; this.tabs = [];
    this.active = ''; this.metadata = []; this.cursor = ''; this.previousCursors = [];
    document.querySelector('#databaseNewQuery').addEventListener('click', () => this.newQuery());
    document.querySelector('#databaseRefresh').addEventListener('click', () => this.open(this.remote));
  }

  async open(remote) {
    if (!remote) return;
    this.remote = remote;
    this.databases = []; this.tables = {}; this.tabs = [{ id: 'overview', type: 'overview', title: '对象浏览器' }];
    this.active = 'overview'; this.cursor = '';
    document.querySelector('#databaseSurface').classList.remove('hidden');
    document.querySelector('#fileSurface').classList.add('hidden');
    document.querySelector('#databaseSecurity').textContent = remote.security || 'MySQL';
    this.renderTabs(); this.renderContent();
    try {
      const result = await this.api(`/api/mysql/databases?${params({ id: remote.id, limit: 200 })}`);
      this.databases = result.entries || [];
      this.renderTree();
      if (remote.root) await this.loadTables(remote.root);
    } catch (error) { this.toast(error.message, 'error'); }
  }

  close() {
    this.remote = null; this.tabs = [];
    document.querySelector('#databaseSurface').classList.add('hidden');
    document.querySelector('#fileSurface').classList.remove('hidden');
  }

  addTab(type, title, values = {}) {
    const id = `${type}-${Date.now()}-${Math.random().toString(16).slice(2)}`;
    this.tabs.push({ id, type, title, ...values });
    this.active = id;
    this.renderTabs(); this.renderContent();
    return id;
  }

  activate(id) {
    this.active = id;
    this.renderTabs(); this.renderContent();
  }

  closeTab(id) {
    this.tabs = this.tabs.filter(tab => tab.id !== id);
    if (this.active === id) this.active = this.tabs.at(-1)?.id || 'overview';
    if (!this.tabs.length) this.tabs = [{ id: 'overview', type: 'overview', title: '对象浏览器' }];
    this.renderTabs(); this.renderContent();
  }

  renderTabs() {
    const container = document.querySelector('#databaseTabs');
    container.replaceChildren();
    for (const tab of this.tabs) {
      const wrapper = this.node('div', { class: 'database-tab-wrapper', style: 'display:flex;align-items:center' });
      const button = this.node('button', { class: `database-tab ${this.active === tab.id ? 'active' : ''}`, text: tab.title });
      button.addEventListener('click', () => this.activate(tab.id));
      wrapper.append(button);
      if (tab.type !== 'overview') {
        const close = this.node('button', { class: 'database-tab-close', 'aria-label': `关闭 ${tab.title}`, text: '×' });
        close.addEventListener('click', () => this.closeTab(tab.id));
        wrapper.append(close);
      }
      container.append(wrapper);
    }
  }

  renderTree() {
    const tree = document.querySelector('#databaseTree');
    tree.replaceChildren();
    if (!this.databases.length) { tree.append(this.node('div', { class: 'database-tree-empty', text: '没有可见数据库' })); return; }
    for (const database of this.databases) {
      const details = this.node('details');
      const summary = this.node('summary', { text: `${database.name} · 数据库` });
      summary.addEventListener('click', () => { if (!details.open) this.loadTables(database.name); });
      details.append(summary, this.node('div', { class: 'database-tree-tables', 'data-database': database.name }));
      if (this.tables[database.name]) this.renderTreeTables(details, database.name);
      tree.append(details);
    }
  }

  async loadTables(database) {
    const result = await this.api(`/api/mysql/tables?${params({ id: this.remote.id, database, limit: 200 })}`);
    this.tables[database] = result.entries || [];
    const details = [...document.querySelectorAll('.database-tree-tables')].find(item => item.dataset.database === database)?.parentElement;
    if (details) { details.open = true; this.renderTreeTables(details, database); }
  }

  renderTreeTables(details, database) {
    const container = details.querySelector('.database-tree-tables');
    container.replaceChildren();
    for (const table of this.tables[database] || []) {
      const button = this.node('button', { class: 'database-tree-item', text: `${table.name} · ${table.type}` });
      button.addEventListener('click', () => this.openTable(database, table.name));
      container.append(button);
    }
    if (!(this.tables[database] || []).length) container.append(this.node('div', { class: 'database-tree-empty', text: '没有可见表' }));
  }

  async openTable(database, table) {
    const id = this.addTab('data', `${database}.${table}`, { database, table });
    await this.loadRows(database, table, '');
  }

  renderContent() {
    const tab = this.tabs.find(item => item.id === this.active) || this.tabs[0];
    if (!tab) return;
    document.querySelector('#databaseStatus').textContent = tab.title;
    if (tab.type === 'overview') this.renderOverview();
    else if (tab.type === 'data') this.renderRowsTab(tab);
    else if (tab.type === 'query') this.renderQueryTab(tab);
    else if (tab.type === 'structure') this.renderStructureTab(tab);
    else if (tab.type === 'relations') this.renderRelationsTab(tab);
    else if (tab.type === 'analysis') this.renderAnalysisTab(tab);
  }

  renderOverview() {
    const content = document.querySelector('#databaseContent');
    content.replaceChildren();
    content.append(this.node('div', { class: 'database-section-title' }, [this.node('h2', { text: '数据库对象' })]));
    const cards = this.node('div', { class: 'database-cards' });
    cards.append(this.card(this.databases.length, '可见数据库'), this.card(Object.values(this.tables).flat().length, '已加载表'), this.card('SQL / CRUD / ER / 分析', '工作区能力'));
    content.append(cards, this.node('p', { class: 'form-note', text: '从左侧选择数据库和表，或点击“新建查询”开始。所有写操作均需确认。' }));
  }

  card(value, label) {
    const card = this.node('div', { class: 'database-card' });
    card.append(this.node('strong', { text: String(value) }), this.node('span', { text: label }));
    return card;
  }

  async loadRows(database, table, cursor) {
    const tab = this.tabs.find(item => item.id === this.active);
    if (!tab || tab.type !== 'data') return;
    document.querySelector('#databaseStatus').textContent = '正在读取行数据…';
    try {
      const page = await this.api(`/api/mysql/rows?${params({ id: this.remote.id, database, table, cursor, limit: this.getSettings().pageSize })}`);
      tab.page = page; tab.database = database; tab.table = table; tab.cursor = cursor;
      this.metadata = page.columns || [];
      this.renderContent();
      document.querySelector('#databaseStatus').textContent = `${database}.${table} · ${page.rows.length} 行${page.hasMore ? '（还有更多）' : ''}`;
    } catch (error) { this.toast(error.message, 'error'); this.renderContent(); }
  }

  renderRowsTab(tab) {
    const content = document.querySelector('#databaseContent'); content.replaceChildren();
    const actions = this.node('div', { class: 'database-section-actions' });
    for (const [label, action] of [['新增行', () => this.openRowForm(tab, null)], ['表结构', () => this.openStructure(tab)], ['关系图', () => this.openRelations(tab)], ['数据分析', () => this.openAnalysis(tab)], ['导出 CSV', () => this.exportRows(tab)]]) {
      actions.append(this.node('button', { class: 'button secondary compact', text: label, onclick: action }));
    }
    const title = this.node('div', { class: 'database-section-title' }, [this.node('h2', { text: `${tab.database}.${tab.table}` }), actions]);
    content.append(title);
    if (!tab.page) { content.append(this.node('p', { class: 'form-note', text: '正在读取…' })); return; }
    const wrap = this.node('div', { class: 'database-grid-wrap' });
    const table = this.node('table', { class: 'database-grid' });
    const head = this.node('thead'); const header = this.node('tr');
    header.append(this.node('th', { text: '操作' }));
    for (const column of this.metadata) header.append(this.node('th', { text: `${column.name}${column.primary ? ' 🔑' : ''} · ${column.type}` }));
    head.append(header); table.append(head);
    const body = this.node('tbody');
    for (const row of tab.page.rows) {
      const line = this.node('tr');
      const buttons = this.node('td', { class: 'row-actions' });
      buttons.append(this.node('button', { class: 'mini-btn', text: '编辑', onclick: () => this.openRowForm(tab, row) }), this.node('button', { class: 'mini-btn danger-text', text: '删除', onclick: () => this.deleteRow(tab, row) }));
      line.append(buttons);
      row.forEach(value => {
        const cell = this.node('td', { class: value === null ? 'is-null' : '', text: value === null ? 'NULL' : plainCell(value), title: plainCell(value) || 'NULL' });
        line.append(cell);
      });
      body.append(line);
    }
    table.append(body); wrap.append(table); content.append(wrap);
    const meta = this.node('div', { class: 'database-meta' });
    meta.append(this.node('button', { class: 'button secondary compact', text: '上一页', onclick: () => { const previous = tab.previousCursors?.pop(); if (previous !== undefined) this.loadRows(tab.database, tab.table, previous); } }));
    meta.append(this.node('button', { class: 'button secondary compact', text: '下一页', onclick: () => { if (tab.page.hasMore) { tab.previousCursors = [...(tab.previousCursors || []), tab.cursor]; this.loadRows(tab.database, tab.table, tab.page.nextCursor); } } }));
    content.append(meta);
  }

  rowObject(row) {
    const values = {};
    this.metadata.forEach((column, index) => { values[column.name] = row[index]; });
    return values;
  }

  keyObject(row) {
    const all = this.rowObject(row); const keys = {};
    this.metadata.filter(column => column.primary).forEach(column => { keys[column.name] = all[column.name]; });
    return keys;
  }

  openRowForm(tab, row) {
    const wrapper = this.node('div'); const original = row ? this.rowObject(row) : {};
    const inputs = {};
    for (const column of this.metadata) {
      const field = this.node('label', { class: 'field', text: `${column.name} · ${column.type}${column.primary ? ' · 主键' : ''}` });
      const input = nodeOr(this.node, 'input', { value: original[column.name] ?? '', placeholder: column.extra.includes('auto_increment') ? '留空自动递增' : '' });
      input.value = original[column.name] ?? '';
      const nullable = this.node('label', { class: 'database-check' });
      const check = this.node('input', { type: 'checkbox' }); check.checked = original[column.name] === null;
      if (!column.Nullable) check.disabled = true;
      nullable.append(check, this.node('span', { text: 'NULL' }));
      field.append(input, nullable); wrapper.append(field);
      inputs[column.name] = { input, check };
    }
    this.openModal({ title: row ? '编辑行' : '新增行', body: wrapper, confirmText: row ? '保存修改' : '插入', onConfirm: async () => {
      const values = {};
      for (const column of this.metadata) {
        const { input, check } = inputs[column.name];
        if (row && column.primary) continue;
        if (!row && !input.value && (column.extra.includes('auto_increment') || original[column.name] === undefined)) continue;
        values[column.name] = check.checked ? null : input.value;
      }
      const action = row ? 'update' : 'insert';
      await this.api(`/api/mysql/rows?${params({ id: this.remote.id })}`, { method: 'POST', json: { action, database: tab.database, table: tab.table, values, keys: row ? this.keyObject(row) : {} } });
      this.toast(action === 'insert' ? '已插入行' : '已保存行', 'success');
      await this.loadRows(tab.database, tab.table, tab.cursor || '');
      return true;
    } });
  }

  async deleteRow(tab, row) {
    if (!this.metadata.some(column => column.primary)) { this.toast('无主键表不支持隐式行删除，请使用 SQL', 'error'); return; }
    if (!await this.confirmAction('确认删除行', '将按完整主键删除 1 行，此操作不可撤销。', '删除', true)) return;
    try {
      await this.api(`/api/mysql/rows?${params({ id: this.remote.id })}`, { method: 'POST', json: { action: 'delete', database: tab.database, table: tab.table, values: {}, keys: this.keyObject(row) } });
      this.toast('已删除行', 'success'); await this.loadRows(tab.database, tab.table, tab.cursor || '');
    } catch (error) { this.toast(error.message, 'error'); }
  }

  exportRows(tab) {
    if (!tab.page) return;
    const lines = [this.metadata.map(column => csvCell(column.name)).join(',')];
    for (const row of tab.page.rows) lines.push(row.map(csvCell).join(','));
    const blob = new Blob([lines.join('\n')], { type: 'text/csv;charset=utf-8' });
    const url = URL.createObjectURL(blob); const link = this.node('a', { href: url, download: `${tab.table}.csv` });
    document.body.append(link); link.click(); link.remove(); setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  openStructure(tab) {
    this.addTab('structure', `结构 · ${tab.table}`, { database: tab.database, table: tab.table, metadata: this.metadata });
  }

  renderStructureTab(tab) {
    const content = document.querySelector('#databaseContent'); content.replaceChildren();
    const add = this.node('button', { class: 'button primary compact', text: '添加列', onclick: () => this.addColumn(tab) });
    content.append(this.node('div', { class: 'database-section-title' }, [this.node('h2', { text: `表结构 · ${tab.table}` }), add]));
    const wrap = this.node('div', { class: 'database-grid-wrap' }); const table = this.node('table', { class: 'database-grid' });
    table.append(this.node('thead'), this.node('tbody'));
    const header = this.node('tr'); for (const label of ['列', '类型', 'NULL', '默认值', '主键', '额外']) header.append(this.node('th', { text: label }));
    table.tHead.append(header);
    for (const column of tab.metadata) {
      const row = this.node('tr');
      for (const value of [column.name, column.type, column.nullable ? 'YES' : 'NO', column.default, column.primary ? 'PRI' : '', column.extra]) row.append(this.node('td', { text: plainCell(value) ?? '' }));
      table.tBodies[0].append(row);
    }
    wrap.append(table); content.append(wrap);
  }

  addColumn(tab) {
    const wrapper = this.node('div');
    const name = this.node('input', { required: 'required', placeholder: '列名，仅字母数字下划线' });
    const type = this.node('select'); for (const value of ['INT', 'BIGINT', 'VARCHAR(255)', 'TEXT', 'DECIMAL(18,4)', 'DATETIME', 'DATE', 'BLOB']) type.append(this.node('option', { value, text: value }));
    const nullable = this.node('input', { type: 'checkbox' }); nullable.checked = true;
    wrapper.append(this.node('label', { class: 'field', text: '列名' }, [name]), this.node('label', { class: 'field', text: '类型' }, [type]), this.node('label', { class: 'database-check' }, [nullable, this.node('span', { text: '允许 NULL' })]));
    this.openModal({ title: '添加列', body: wrapper, confirmText: '生成并执行 DDL', onConfirm: async () => {
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name.value)) { this.toast('列名格式无效', 'error'); return false; }
      const sql = `ALTER TABLE \`${tab.database}\`.\`${tab.table}\` ADD COLUMN \`${name.value}\` ${type.value} ${nullable.checked ? 'NULL' : 'NOT NULL'}`;
      await this.executeWrite(tab, [sql], true);
      await this.loadRows(tab.database, tab.table, '');
      return true;
    } });
  }

  newQuery() { if (this.remote) this.addTab('query', 'SQL 查询', { database: this.tabs.find(tab => tab.type === 'data')?.database || this.remote.root || '', sql: '', results: null }); }

  renderQueryTab(tab) {
    const content = document.querySelector('#databaseContent'); content.replaceChildren();
    const databaseInput = this.node('input', { value: tab.database, placeholder: '可选数据库' }); databaseInput.value = tab.database;
    const textarea = this.node('textarea', { class: 'database-sql', placeholder: 'SELECT * FROM table_name LIMIT 100;' }); textarea.value = tab.sql;
    const atomic = this.node('input', { type: 'checkbox' }); atomic.checked = tab.atomic !== false;
    const run = this.node('button', { class: 'button primary compact', text: '执行', onclick: async () => { tab.database = databaseInput.value.trim(); tab.sql = textarea.value; tab.atomic = atomic.checked; await this.runQuery(tab); } });
    content.append(this.node('div', { class: 'database-section-title' }, [this.node('h2', { text: 'SQL 工作台' }), run]), this.node('label', { class: 'field', text: '默认数据库（可选）' }, [databaseInput]), textarea, this.node('label', { class: 'database-check' }, [atomic, this.node('span', { text: 'DML 使用原子事务（DDL 请单独执行）' })]));
    if (tab.results) this.renderQueryResults(tab, content);
  }

  isWriteSQL(sql) { return !/^\s*(SELECT|SHOW|DESC|DESCRIBE|EXPLAIN)\b/i.test(sql); }
  isDestructiveSQL(sql) { return /^\s*(DROP|TRUNCATE|GRANT|REVOKE)\b/i.test(sql) || (/^\s*(UPDATE|DELETE)\b/i.test(sql) && !/\bWHERE\b/i.test(sql)); }

  async runQuery(tab) {
    const statements = splitSQLStatements(tab.sql);
    if (statements.some(statement => /^\s*DELIMITER\b/i.test(statement))) { this.toast('当前 SQL 工作台不支持 DELIMITER 脚本', 'error'); return; }
    if (!statements.length) { this.toast('请输入 SQL', 'error'); return; }
    const write = statements.some(statement => this.isWriteSQL(statement));
    try {
      if (write) {
        if (!await this.confirmAction('确认执行写 SQL', `将执行 ${statements.length} 条写语句。数据库账号权限决定最终能否执行。`, '执行', true)) return;
        if (statements.some(statement => this.isDestructiveSQL(statement)) && !await this.confirmAction('确认破坏性操作', '包含 DROP、TRUNCATE、无条件 UPDATE/DELETE 或权限语句，请再次确认。', '确认执行', true)) return;
        const result = await this.api(`/api/mysql/execute?${params({ id: this.remote.id })}`, { method: 'POST', json: { database: tab.database, statements, atomic: tab.atomic, confirmWrite: true, confirmDestructive: true } });
        tab.results = result.results;
      } else {
        const result = await this.api(`/api/mysql/query?${params({ id: this.remote.id })}`, { method: 'POST', json: { database: tab.database, statements } });
        tab.results = result.results;
      }
      this.renderContent();
    } catch (error) { this.toast(error.message, 'error', 6000); }
  }

  async executeWrite(tab, statements, atomic) {
    if (!await this.confirmAction('确认执行 DDL', statements[0], '执行', true)) throw new Error('已取消');
    const result = await this.api(`/api/mysql/execute?${params({ id: this.remote.id })}`, { method: 'POST', json: { database: tab.database, statements, atomic, confirmWrite: true, confirmDestructive: true } });
    this.toast('写操作已执行', 'success'); return result;
  }

  renderQueryResults(tab, content) {
    for (const result of tab.results) {
      const section = this.node('div', { class: 'database-result' });
      if (result.affectedRows !== undefined) {
        section.append(this.node('p', { class: 'form-note', text: `影响行数 ${result.affectedRows} · Last Insert ID ${result.lastInsertId} · ${result.committed ? '已提交' : '未提交'}` }));
      } else {
        section.append(this.renderGrid(result.columns, result.rows));
        if (result.truncated) section.append(this.node('p', { class: 'form-note', text: '结果已截断为 200 行' }));
      }
      content.append(section);
    }
  }

  renderGrid(columns, rows) {
    const wrap = this.node('div', { class: 'database-grid-wrap' }); const table = this.node('table', { class: 'database-grid' });
    const head = this.node('tr'); for (const column of columns) head.append(this.node('th', { text: column }));
    table.append(this.node('thead'), this.node('tbody')); table.tHead.append(head);
    for (const values of rows) { const row = this.node('tr'); for (const value of values) row.append(this.node('td', { class: value === null ? 'is-null' : '', text: value === null ? 'NULL' : plainCell(value) })); table.tBodies[0].append(row); }
    wrap.append(table); return wrap;
  }

  async openRelations(tab) {
    const id = this.addTab('relations', `关系 · ${tab.database}`, { database: tab.database, tables: this.tables[tab.database] || [], relations: [] });
    try {
      const result = await this.api(`/api/mysql/relations?${params({ id: this.remote.id, database: tab.database })}`);
      const active = this.tabs.find(item => item.id === id); active.relations = result.relations || []; active.tables = this.tables[tab.database] || [];
      this.renderContent();
    } catch (error) { this.toast(error.message, 'error'); }
  }

  renderRelationsTab(tab) {
    const content = document.querySelector('#databaseContent'); content.replaceChildren();
    content.append(this.node('div', { class: 'database-section-title' }, [this.node('h2', { text: '表关系展开图' }), this.node('span', { class: 'form-note', text: `${tab.tables.length} 表 · ${tab.relations?.length || 0} 外键` })]));
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg'); svg.setAttribute('class', 'database-relations'); svg.setAttribute('viewBox', '0 0 1000 600');
    const positions = {};
    tab.tables.forEach((table, index) => { positions[table.name] = { x: 30 + (index % 4) * 240, y: 25 + Math.floor(index / 4) * 105, width: 210, height: 78 }; });
    for (const relation of tab.relations || []) {
      const from = positions[relation.table], to = positions[relation.referencedTable]; if (!from || !to) continue;
      const line = document.createElementNS('http://www.w3.org/2000/svg', 'line');
      for (const [key, value] of Object.entries({ x1: from.x + 105, y1: from.y + 39, x2: to.x + 105, y2: to.y + 39, class: 'relation-edge' })) line.setAttribute(key, value);
      svg.append(line);
    }
    for (const table of tab.tables) {
      const position = positions[table.name]; const group = document.createElementNS('http://www.w3.org/2000/svg', 'g'); group.setAttribute('class', 'relation-node'); group.setAttribute('transform', `translate(${position.x} ${position.y})`);
      const rect = document.createElementNS('http://www.w3.org/2000/svg', 'rect'); for (const [key, value] of Object.entries({ width: position.width, height: position.height, rx: 8 })) rect.setAttribute(key, value);
      const title = document.createElementNS('http://www.w3.org/2000/svg', 'text'); title.setAttribute('x', 10); title.setAttribute('y', 22); title.textContent = table.name;
      const meta = document.createElementNS('http://www.w3.org/2000/svg', 'text'); meta.setAttribute('x', 10); meta.setAttribute('y', 43); meta.textContent = `${table.engine || 'VIEW'} · 约 ${table.rows} 行`;
      const expand = document.createElementNS('http://www.w3.org/2000/svg', 'text'); expand.setAttribute('x', 10); expand.setAttribute('y', 63); expand.textContent = `${(tab.relations || []).filter(item => item.table === table.name || item.referencedTable === table.name).length} 条关系`;
      group.append(rect, title, meta, expand); group.addEventListener('click', () => this.openTable(tab.database, table.name)); svg.append(group);
    }
    content.append(svg);
  }

  openAnalysis(tab) {
    this.addTab('analysis', `分析 · ${tab.table}`, { database: tab.database, table: tab.table, metadata: this.metadata, heatmap: [], distribution: [], profile: null });
    this.loadAnalysis();
  }

  async loadAnalysis() {
    const tab = this.tabs.find(item => item.id === this.active && item.type === 'analysis');
    if (!tab) return;
    try {
      const sample = this.getSettings().analysisSampleSize;
      const [profile, heatmap, distribution] = await Promise.all([
        this.api(`/api/mysql/profile?${params({ id: this.remote.id, database: tab.database, table: tab.table, sampleSize: sample })}`),
        this.api(`/api/mysql/heatmap?${params({ id: this.remote.id, database: tab.database, table: tab.table, x: tab.x || tab.metadata[0]?.name, y: tab.y || tab.metadata[0]?.name, metric: 'count', sampleSize: sample })}`),
        this.api(`/api/mysql/distribution?${params({ id: this.remote.id, database: tab.database, table: tab.table, category: tab.category || tab.metadata[0]?.name, metric: 'count', sampleSize: sample })}`),
      ]);
      tab.profile = profile; tab.heatmap = heatmap.cells || []; tab.distribution = distribution.values || [];
      this.renderContent();
    } catch (error) { this.toast(error.message, 'error'); }
  }

  renderAnalysisTab(tab) {
    const content = document.querySelector('#databaseContent'); content.replaceChildren();
    content.append(this.node('div', { class: 'database-section-title' }, [this.node('h2', { text: `数据分析 · ${tab.table}` }), this.node('span', { class: 'form-note', text: '样本分析，非全量结论' })]));
    if (!tab.profile) { content.append(this.node('p', { class: 'form-note', text: '正在分析…' })); return; }
    const cards = this.node('div', { class: 'database-cards' });
    cards.append(this.card(tab.profile.table.rows, '表估算行数'), this.card(tab.profile.columns.length, '分析列数'), this.card(tab.profile.sampleSize, '样本上限'));
    content.append(cards);
    const controls = this.node('div', { class: 'database-chart-controls' });
    controls.append(this.analysisSelect('X 维度', tab.metadata, tab.x, value => { tab.x = value; }), this.analysisSelect('Y 维度', tab.metadata, tab.y, value => { tab.y = value; }), this.analysisSelect('爆炸图分类', tab.metadata, tab.category, value => { tab.category = value; }));
    const refresh = this.node('button', { class: 'button secondary compact', text: '重新分析', onclick: () => this.loadAnalysis() }); controls.append(refresh); content.append(controls);
    content.append(this.node('h3', { text: '数据热力图' }), this.renderHeatmap(tab.heatmap));
    content.append(this.node('h3', { text: '爆炸饼图 / 分类占比' }), this.renderPie(tab.distribution));
    const numeric = tab.profile.columns.find(column => column.histogram?.length);
    if (numeric) { content.append(this.node('h3', { text: `数值分布 · ${numeric.name}` }), this.renderBars(numeric.histogram)); }
    const trending = tab.profile.columns.find(column => column.trend?.length);
    if (trending) { content.append(this.node('h3', { text: `时间趋势 · ${trending.name}` }), this.renderBars(trending.trend)); }
    const topColumns = this.node('div', { class: 'database-cards' });
    for (const column of tab.profile.columns.slice(0, 8)) topColumns.append(this.card(`${column.nullCount}/${column.sample}`, `${column.name} · NULL/样本 · 基数 ${column.distinct}`));
    content.append(topColumns);
  }

  analysisSelect(label, columns, current, change) {
    const labelElement = this.node('label', { text: label }); const select = this.node('select');
    for (const column of columns) { const option = this.node('option', { value: column.name, text: column.name }); option.selected = column.name === current; select.append(option); }
    select.addEventListener('change', () => change(select.value)); labelElement.append(select); return labelElement;
  }

  renderHeatmap(cells) {
    const xs = [...new Set(cells.map(cell => String(cell.x)))].slice(0, 25), ys = [...new Set(cells.map(cell => String(cell.y)))].slice(0, 25);
    const max = Math.max(1, ...cells.map(cell => cell.value));
    const grid = this.node('div', { class: 'database-heatmap' }); grid.style.gridTemplateColumns = `repeat(${Math.max(1, xs.length)}, minmax(34px, 1fr))`;
    for (const y of ys) for (const x of xs) {
      const cell = cells.find(item => String(item.x) === x && String(item.y) === y); const value = cell?.value || 0;
      const element = this.node('div', { class: 'heatmap-cell', text: String(value), title: `${x} / ${y}: ${value}` });
      element.style.background = `rgba(91,91,214,${Math.max(.08, value / max)})`; grid.append(element);
    }
    if (!cells.length) grid.append(this.node('p', { class: 'form-note', text: '没有可显示的数据' }));
    return grid;
  }

  renderPie(values) {
    const total = values.reduce((sum, item) => sum + Number(item.count), 0) || 1;
    const colors = ['#5b5bd6', '#25a675', '#e5a43b', '#dc5a65', '#4a92d9', '#9a66d5', '#df6a9d', '#38a08b', '#657087'];
    const wrapper = this.node('div', { class: 'database-chart-flex' });
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg'); svg.setAttribute('class', 'database-pie'); svg.setAttribute('viewBox', '0 0 260 260');
    let angle = -Math.PI / 2;
    values.forEach((item, index) => {
      const portion = Number(item.count) / total; const end = angle + portion * Math.PI * 2;
      const explode = index === 0 ? 10 : 0; const middle = (angle + end) / 2;
      const centerX = 130 + Math.cos(middle) * explode, centerY = 130 + Math.sin(middle) * explode;
      const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
      path.setAttribute('d', this.piePath(centerX, centerY, 96, angle, end)); path.setAttribute('fill', colors[index % colors.length]); path.setAttribute('stroke', 'var(--surface)'); path.setAttribute('stroke-width', '2');
      const title = document.createElementNS('http://www.w3.org/2000/svg', 'title'); title.textContent = `${plainCell(item.value)} · ${(portion * 100).toFixed(1)}%`; path.append(title); svg.append(path); angle = end;
    });
    const legend = this.node('div', { class: 'database-legend' });
    values.forEach((item, index) => { const row = this.node('div', { class: 'database-legend-item' }); row.append(this.node('span', { class: 'database-legend-swatch', style: `background:${colors[index % colors.length]}` }), this.node('span', { text: `${plainCell(item.value)} · ${item.count} · ${(Number(item.count) / total * 100).toFixed(1)}%` })); legend.append(row); });
    wrapper.append(svg, legend); return wrapper;
  }

  piePath(cx, cy, radius, start, end) {
    const x1 = cx + radius * Math.cos(start), y1 = cy + radius * Math.sin(start), x2 = cx + radius * Math.cos(end), y2 = cy + radius * Math.sin(end);
    return `M ${cx} ${cy} L ${x1} ${y1} A ${radius} ${radius} 0 ${end - start > Math.PI ? 1 : 0} 1 ${x2} ${y2} Z`;
  }

  renderBars(buckets) {
    const wrapper = this.node('div'); const bars = this.node('div', { class: 'database-bars' }); const labels = this.node('div', { class: 'database-bar-labels' });
    const max = Math.max(1, ...buckets.map(bucket => bucket.count));
    for (const bucket of buckets) { bars.append(this.node('div', { class: 'database-bar', style: `height:${Math.max(2, bucket.count / max * 100)}%`, title: `${bucket.label}: ${bucket.count}` })); labels.append(this.node('span', { text: bucket.label })); }
    wrapper.append(bars, labels); return wrapper;
  }
}

function nodeOr(node, tag, options) { return node(tag, options); }
