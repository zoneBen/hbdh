'use strict';

(function () {
  const $ = (id) => document.getElementById(id);

  const state = {
    loggedIn: false,
    configLoaded: false,
    pollTimer: null,
    toastTimer: null,
  };

  class ApiError extends Error {
    constructor(message, status) {
      super(message);
      this.status = status || 0;
    }
  }

  async function api(path, options) {
    const opts = options || {};
    const method = opts.method || 'GET';
    const headers = { 'X-HBDH-CSRF': '1' };
    if (opts.body !== undefined) {
      headers['Content-Type'] = 'application/json';
    }
    let response;
    try {
      response = await fetch(path, {
        method: method,
        headers: headers,
        credentials: 'same-origin',
        body: opts.body,
      });
    } catch (err) {
      throw new ApiError('网络连接中断，请检查服务状态', 0);
    }
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      const message = data.error || data.msg || ('请求失败 (' + response.status + ')');
      throw new ApiError(message, response.status);
    }
    return data;
  }

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function toast(message, isError) {
    const node = $('toast');
    node.textContent = message;
    node.classList.toggle('is-error', !!isError);
    node.classList.add('show');
    clearTimeout(state.toastTimer);
    state.toastTimer = setTimeout(() => node.classList.remove('show'), 3800);
  }

  function setError(id, message) {
    $(id).textContent = message || '';
  }

  /* ---------------- auth ---------------- */

  function showLogin() {
    state.loggedIn = false;
    state.configLoaded = false;
    stopPolling();
    $('app-view').hidden = true;
    $('login-view').hidden = false;
    const password = $('login-password');
    password.value = '';
    setTimeout(() => password.focus(), 60);
  }

  function showApp(data) {
    state.loggedIn = true;
    $('login-view').hidden = true;
    $('app-view').hidden = false;
    if (!state.configLoaded) {
      fillConfig(data);
      state.configLoaded = true;
    }
    renderStatus(data);
    startPolling();
  }

  async function handleLogin(event) {
    event.preventDefault();
    setError('login-error', '');
    const username = $('login-username').value.trim();
    const password = $('login-password').value;
    const button = event.target.querySelector('button[type="submit"]');
    button.disabled = true;
    try {
      await api('/api/login', {
        method: 'POST',
        body: JSON.stringify({ username: username, password: password }),
      });
      const data = await api('/api/status');
      showApp(data);
      toast('已进入控制台');
    } catch (err) {
      setError('login-error', err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function handleLogout() {
    try {
      await api('/api/logout', { method: 'POST' });
    } catch (err) {
      /* logging out locally is enough */
    }
    toast('已退出登录');
    showLogin();
  }

  /* ---------------- status rendering ---------------- */

  function renderStatus(data) {
    $('version').textContent = data.version ? 'v' + data.version : '—';
    $('metric-port').textContent = data.listen_port || '—';
    $('metric-offset').textContent = data.port_offset > 0 ? '+' + data.port_offset : String(data.port_offset);
    const listener = new Map();
    (data.ports || []).forEach((item) => listener.set(item.port, item));
    $('metric-modbus').textContent = (data.totals && data.totals.ports) || 0;
    $('metric-listening').textContent = ((data.totals && data.totals.listening) || 0) + ' 在线';
    $('metric-alarm').textContent = (data.totals && data.totals.alarms) || 0;
    $('metric-stale').textContent = ((data.totals && data.totals.stale) || 0) + ' 数据超时';
    $('refresh-time').textContent = new Date().toLocaleTimeString('zh-CN', { hour12: false });
    renderMappings(data.mappings || [], listener);
    markOnline(true);
  }

  function renderMappings(mappings, listener) {
    const list = $('mapping-list');
    clear(list);
    $('mapping-count').textContent = mappings.length + ' 台';
    $('mapping-empty').hidden = mappings.length > 0;
    mappings.forEach((mapping) => list.appendChild(buildMapping(mapping, listener)));
  }

  function mappingSeverity(mapping) {
    let hasData = false;
    let stale = false;
    let alarm = false;
    (mapping.ports || []).forEach((port) => {
      if (port.cab_status === 1 || port.smoke_status === 1) hasData = true;
      if (port.cab_status === 2 || port.smoke_status === 2) stale = true;
      if (port.smoke_state === 2) alarm = true;
    });
    if (alarm) return { label: '烟感告警', className: 'is-warn' };
    if (stale) return { label: '数据超时', className: 'is-stale' };
    if (hasData) return { label: '运行正常', className: 'is-ok' };
    return { label: '等待数据', className: 'is-idle' };
  }

  function buildMapping(mapping, listener) {
    const card = el('article', 'mapping-card');

    const head = el('header', 'mapping-head');
    head.appendChild(el('span', 'id-badge', 'ID ' + pad2(mapping.id)));
    const identity = el('div', 'identity');
    identity.appendChild(el('h3', 'one-key', mapping.onekey));
    const meta = [];
    meta.push('来源 ' + (mapping.source_ip || '不限'));
    meta.push((mapping.ports || []).length + ' 个端口');
    meta.push('槽位 ' + (mapping.slots || 0));
    if (mapping.device_ip) meta.push('设备 ' + mapping.device_ip);
    if (mapping.device_version) meta.push('版本 ' + mapping.device_version);
    meta.push('最近上报 ' + ageText(mapping.last_seen_seconds));
    identity.appendChild(el('p', 'mapping-meta', meta.join(' · ')));
    head.appendChild(identity);

    const severity = mappingSeverity(mapping);
    head.appendChild(el('span', 'state-chip ' + severity.className, severity.label));
    card.appendChild(head);

    const grid = el('div', 'port-grid');
    (mapping.ports || []).forEach((port) => grid.appendChild(buildPort(port, listener.get(port.port))));
    if (!mapping.ports || mapping.ports.length === 0) {
      const note = el('div', 'port-cell is-empty');
      note.appendChild(el('p', 'mapping-meta', '尚未建立端口。设备上报数据后将自动创建，或由 registChest/resetModule 返回的数量预建。'));
      grid.appendChild(note);
    }
    card.appendChild(grid);
    return card;
  }

  function buildPort(port, listener) {
    const cell = el('div', 'port-cell');

    const head = el('div', 'port-head');
    head.appendChild(el('span', 'port-num', 'NUM ' + pad2(port.num)));
    const badge = el('span', 'port-no mono', String(port.port));
    if (listener && !listener.listening) {
      badge.textContent = port.port + ' · 未监听';
    }
    head.appendChild(badge);
    cell.appendChild(head);

    const readings = el('dl', 'port-readings');
    readings.appendChild(reading('T1', tempText(port.temp1), port.temp1 === 0));
    readings.appendChild(reading('T2', tempText(port.temp2), port.temp2 === 0));
    readings.appendChild(reading('湿度', humText(port.hum), port.hum === 0));
    readings.appendChild(reading('均温', tempText(port.avg_temp), port.avg_temp === 0));
    readings.appendChild(reading('柜外', outTempText(port.out_temp), false));
    readings.appendChild(reading('监听', listener && listener.listening ? '在线' : '离线', !(listener && listener.listening)));
    cell.appendChild(readings);

    const status = el('div', 'port-status');
    status.appendChild(ledRow(statusLed(port.cab_status), '温湿度', statusText(port.cab_status)));
    status.appendChild(ledRow(statusLed(port.smoke_status), '烟感数据', statusText(port.smoke_status)));
    const smoke = smokeStateText(port.smoke_state);
    status.appendChild(ledRow(smoke.className, '烟感状态', smoke.label));
    cell.appendChild(status);

    const age = [];
    age.push('温湿度 ' + ageText(port.last_cab_seconds));
    age.push('烟感 ' + ageText(port.last_smoke_seconds));
    if (listener && listener.last_error) age.push(listener.last_error);
    cell.appendChild(el('div', 'port-age', age.join(' · ')));
    return cell;
  }

  function reading(label, value, muted) {
    const row = el('div', 'reading');
    row.appendChild(el('span', 'reading-label', label));
    row.appendChild(el('span', 'reading-value' + (muted ? ' is-muted' : ''), value));
    return row;
  }

  function ledRow(className, label, value) {
    const row = el('span', 'led-row');
    row.appendChild(el('i', 'led ' + className));
    row.appendChild(el('span', null, label + ' ' + value));
    return row;
  }

  function statusLed(code) {
    if (code === 1) return 'is-ok';
    if (code === 2) return 'is-stale';
    return '';
  }

  function statusText(code) {
    if (code === 1) return '正常';
    if (code === 2) return '超时';
    if (code === 0) return '等待';
    return '未知';
  }

  function smokeStateText(code) {
    if (code === 1) return { label: '正常', className: 'is-ok' };
    if (code === 2) return { label: '告警', className: 'is-warn' };
    return { label: '未初始化', className: '' };
  }

  function tempText(value) {
    if (typeof value !== 'number') return '—';
    return value.toFixed(1) + '°';
  }

  function humText(value) {
    if (typeof value !== 'number') return '—';
    return value.toFixed(1) + '%';
  }

  function outTempText(value) {
    if (typeof value !== 'number') return '—';
    if (Math.abs(value - 127) < 0.001) return '127 缺省';
    return value.toFixed(1) + '°';
  }

  function pad2(value) {
    return String(value).padStart(2, '0');
  }

  function ageText(seconds) {
    if (seconds === null || seconds === undefined) return '未收到';
    if (seconds < 60) return seconds + ' 秒前';
    if (seconds < 3600) return Math.floor(seconds / 60) + ' 分钟前';
    if (seconds < 86400) return Math.floor(seconds / 3600) + ' 小时前';
    return Math.floor(seconds / 86400) + ' 天前';
  }

  function markOnline(online) {
    const pill = $('health-pill');
    const text = $('health-text');
    pill.classList.toggle('is-ok', online);
    pill.classList.toggle('is-warn', !online);
    text.textContent = online ? '运行中' : '连接中断';
  }

  /* ---------------- configuration ---------------- */

  function fillConfig(data) {
    $('cfg-listen').value = data.listen_port;
    $('cfg-offset').value = data.port_offset;
    const editor = $('mapping-editor');
    clear(editor);
    (data.mappings || []).forEach((mapping) => editor.appendChild(editorRow(mapping)));
    if (editor.children.length === 0) {
      editor.appendChild(editorRow(null));
    }
  }

  function editorRow(mapping) {
    const row = el('div', 'editor-row');

    const id = el('input');
    id.type = 'number';
    id.className = 'row-id';
    id.placeholder = 'ID';
    id.min = '1';
    id.max = '65535';
    id.required = true;
    id.value = mapping ? String(mapping.id) : '';
    id.setAttribute('aria-label', '映射 id');

    const key = el('input');
    key.type = 'text';
    key.className = 'row-key';
    key.placeholder = 'onekey';
    key.maxLength = 64;
    key.required = true;
    key.value = mapping ? mapping.onekey : '';
    key.setAttribute('aria-label', '设备 onekey');

    const source = el('input');
    source.type = 'text';
    source.className = 'row-src';
    source.placeholder = '来源 IP（可选）';
    source.setAttribute('aria-label', '来源 IP 限制');
    source.value = mapping ? (mapping.source_ip || '') : '';

    const remove = el('button', 'row-remove', '×');
    remove.type = 'button';
    remove.title = '删除此映射';
    remove.setAttribute('aria-label', '删除此映射');
    remove.addEventListener('click', () => {
      const editor = $('mapping-editor');
      row.remove();
      if (editor.children.length === 0) editor.appendChild(editorRow(null));
    });

    row.appendChild(id);
    row.appendChild(key);
    row.appendChild(source);
    row.appendChild(remove);
    return row;
  }

  function collectMappings() {
    const rows = Array.from($('mapping-editor').querySelectorAll('.editor-row'));
    const mappings = [];
    const seenIds = new Set();
    const seenKeys = new Set();
    for (const row of rows) {
      const idInput = row.querySelector('.row-id');
      const keyInput = row.querySelector('.row-key');
      const sourceInput = row.querySelector('.row-src');
      const idRaw = idInput.value.trim();
      const key = keyInput.value.trim();
      const source = sourceInput.value.trim();
      idInput.removeAttribute('aria-invalid');
      keyInput.removeAttribute('aria-invalid');
      if (idRaw === '' && key === '' && source === '') continue;
      if (idRaw === '' || key === '') {
        throw new ApiError('每条映射都必须填写 id 与 onekey');
      }
      const id = Number(idRaw);
      if (!Number.isInteger(id) || id < 1 || id > 65535) {
        idInput.setAttribute('aria-invalid', 'true');
        throw new ApiError('id 必须是 1-65535 之间的整数');
      }
      if (seenIds.has(id)) throw new ApiError('存在重复的 id：' + id);
      if (seenKeys.has(key)) throw new ApiError('存在重复的 onekey：' + key);
      seenIds.add(id);
      seenKeys.add(key);
      mappings.push({ id: id, onekey: key, source_ip: source });
    }
    return mappings;
  }

  async function handleConfigSave(event) {
    event.preventDefault();
    setError('config-error', '');
    const button = event.target.querySelector('button[type="submit"]');
    button.disabled = true;
    try {
      const mappings = collectMappings();
      const listenPort = Number($('cfg-listen').value);
      const offset = Number($('cfg-offset').value);
      if (!Number.isInteger(listenPort) || listenPort < 1 || listenPort > 65535) {
        throw new ApiError('启动端口必须是 1-65535 之间的整数');
      }
      if (!Number.isInteger(offset) || offset < -50000 || offset > 50000) {
        throw new ApiError('端口偏移必须在 -50000 到 50000 之间');
      }
      const result = await api('/api/config', {
        method: 'POST',
        body: JSON.stringify({ listen_port: listenPort, port_offset: offset, mappings: mappings }),
      });
      if (result.listen_port_changed) {
        toast('端口已切换，正在跳转到新地址…');
        setTimeout(() => {
          window.location.href = buildOrigin(result.listen_port);
        }, 1200);
        return;
      }
      toast('配置已保存并应用');
      const data = await api('/api/status');
      state.configLoaded = true;
      fillConfig(data);
      renderStatus(data);
    } catch (err) {
      setError('config-error', err.message);
    } finally {
      button.disabled = false;
    }
  }

  function buildOrigin(port) {
    let host = window.location.hostname;
    if (host.indexOf(':') !== -1 && host.charAt(0) !== '[') {
      host = '[' + host + ']';
    }
    return window.location.protocol + '//' + host + ':' + port + '/';
  }

  async function handlePasswordSave(event) {
    event.preventDefault();
    setError('password-error', '');
    const oldPassword = $('pwd-old').value;
    const newPassword = $('pwd-new').value;
    const button = event.target.querySelector('button[type="submit"]');
    button.disabled = true;
    try {
      if (newPassword.length < 8) throw new ApiError('新密码至少 8 位');
      await api('/api/password', {
        method: 'POST',
        body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
      });
      toast('密码已更新，请重新登录');
      $('password-form').reset();
      setTimeout(showLogin, 1400);
    } catch (err) {
      setError('password-error', err.message);
    } finally {
      button.disabled = false;
    }
  }

  /* ---------------- polling ---------------- */

  function startPolling() {
    stopPolling();
    state.pollTimer = setInterval(() => {
      if (document.hidden) return;
      refreshStatus();
    }, 3000);
  }

  function stopPolling() {
    if (state.pollTimer) {
      clearInterval(state.pollTimer);
      state.pollTimer = null;
    }
  }

  async function refreshStatus() {
    if (!state.loggedIn) return;
    try {
      const data = await api('/api/status');
      renderStatus(data);
    } catch (err) {
      if (err.status === 401) {
        showLogin();
        toast('会话已过期，请重新登录', true);
        return;
      }
      markOnline(false);
    }
  }

  /* ---------------- bootstrap ---------------- */

  function bindEvents() {
    $('login-form').addEventListener('submit', handleLogin);
    $('logout-btn').addEventListener('click', handleLogout);
    $('config-form').addEventListener('submit', handleConfigSave);
    $('password-form').addEventListener('submit', handlePasswordSave);
    $('add-mapping').addEventListener('click', () => {
      const editor = $('mapping-editor');
      const row = editorRow(null);
      editor.appendChild(row);
      const input = row.querySelector('.row-id');
      if (input) input.focus();
    });
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && state.loggedIn) refreshStatus();
    });
  }

  async function bootstrap() {
    bindEvents();
    try {
      const data = await api('/api/status');
      showApp(data);
    } catch (err) {
      showLogin();
    }
  }

  bootstrap();
})();
