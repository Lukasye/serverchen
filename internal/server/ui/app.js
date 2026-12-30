var cwd = '';
var $ = function (id) { return document.getElementById(id); };

function show(text, isErr) {
  $('msg').hidden = !text;
  $('msg').textContent = text || '';
  $('msg').className = 'msg' + (isErr ? ' err' : '');
}
function q(p) { return encodeURIComponent(p); }
function join(a, b) { return a ? a + '/' + b : b; }
function fmt(n) { return n < 1024 ? n + ' B' : n < 1048576 ? (n / 1024).toFixed(1) + ' KB' : (n / 1048576).toFixed(1) + ' MB'; }

// view shows one of the pages: loginForm, firstForm, totpForm or app.
function view(name) {
  ['loginForm', 'firstForm', 'totpForm', 'app'].forEach(function (id) { $(id).hidden = id !== name; });
  if (name !== 'app') hideSecrets();
  if (name !== 'totpForm') { $('totpKey').textContent = $('totpCode').value = ''; $('totpQr').querySelector('path').setAttribute('d', ''); }
  if (name !== 'loginForm') { $('password').value = ''; askCode(false); }
}

function api(method, path, body, contentType) {
  var headers = {};
  if (body !== undefined && !contentType) { headers['Content-Type'] = 'application/json'; body = JSON.stringify(body); }
  if (contentType) headers['Content-Type'] = contentType;
  return fetch(path, { method: method, headers: headers, body: body }).then(function (r) {
    return r.text().then(function (t) {
      var data = t ? JSON.parse(t) : {};
      if (r.status === 401 && path !== '/api/login') view('loginForm');
      if (!r.ok) { var err = new Error(data.error || ('HTTP ' + r.status)); err.needCode = data.needCode; throw err; }
      return data;
    });
  });
}

function render(d) {
  cwd = d.path;
  $('cwd').textContent = '/' + cwd;
  $('up').disabled = !cwd;
  var t = $('list');
  t.textContent = '';
  d.entries.forEach(function (e) {
    var tr = document.createElement('tr');
    var name = document.createElement('td');
    if (e.type === 'dir') {
      var a = document.createElement('a');
      a.className = 'dir'; a.textContent = e.name + '/';
      a.onclick = function () { go(join(cwd, e.name)); };
      name.appendChild(a);
    } else { name.textContent = e.name; }
    var size = document.createElement('td');
    size.className = 'num'; size.textContent = e.type === 'file' ? fmt(e.size) : '';
    var date = document.createElement('td');
    date.className = 'num'; date.textContent = new Date(e.mtime).toISOString().slice(0, 16).replace('T', ' ');
    var act = document.createElement('td');
    act.className = 'num';
    if (e.type === 'file') {
      var dl = document.createElement('button');
      dl.textContent = 'Download';
      dl.onclick = function () { download(join(cwd, e.name), e.name); };
      act.appendChild(dl);
      act.appendChild(document.createTextNode(' '));
    }
    var del = document.createElement('button');
    del.textContent = 'Delete';
    del.onclick = function () {
      if (confirm('Delete ' + e.name + (e.type === 'dir' ? ' and everything in it?' : '?'))) {
        run(function () { return api('DELETE', '/api/file?path=' + q(join(cwd, e.name))); }, 'Deleted ' + e.name);
      }
    };
    act.appendChild(del);
    tr.appendChild(name); tr.appendChild(size); tr.appendChild(date); tr.appendChild(act);
    t.appendChild(tr);
  });
  if (!d.entries.length) { var tr2 = document.createElement('tr'); var td = document.createElement('td'); td.className = 'muted'; td.textContent = '(empty)'; tr2.appendChild(td); t.appendChild(tr2); }
}

function go(p) { return api('GET', '/api/files?path=' + q(p)).then(render); }
function refresh() { return go(cwd); }

function run(fn, okText) {
  show('Working...');
  return fn().then(refresh).then(function () { show(okText); }).catch(function (e) { show(e.message, true); });
}

// pct === null shows an indeterminate bar.
function progress(text, pct) {
  $('prog').hidden = !text;
  $('progText').textContent = text || '';
  if (pct === null || pct === undefined) $('progBar').removeAttribute('value');
  else $('progBar').value = pct;
}

function save(url, name, onBytes) {
  return fetch(url).then(function (r) {
    if (!r.ok) throw new Error('HTTP ' + r.status);
    var reader = r.body.getReader();
    var chunks = [];
    var got = 0;
    function read() {
      return reader.read().then(function (x) {
        if (x.done) return new Blob(chunks);
        chunks.push(x.value);
        got += x.value.length;
        onBytes(got, Number(r.headers.get('Content-Length')));
        return read();
      });
    }
    return read();
  }).then(function (b) {
    var a = document.createElement('a');
    a.href = URL.createObjectURL(b); a.download = name; a.click();
  });
}

function download(p, name) {
  show('');
  progress('Downloading ' + name, null);
  save('/api/file?path=' + q(p), name, function (got, total) {
    var pct = total ? Math.floor(got * 100 / total) : null;
    progress('Downloading ' + name + ': ' + fmt(got) + ' of ' + fmt(total), pct);
  }).then(function () { progress(''); }).catch(function (e) { progress(''); show(e.message, true); });
}

// The zip is compressed while it streams, so its final size is unknown. The percentage
// is the share of source bytes the server has compressed, polled from /api/zip-progress.
function zipDownload() {
  var name = (cwd ? cwd.split('/').pop() : 'site') + '.zip';
  var id = Date.now() + '-' + Math.random().toString(36).slice(2);
  var got = 0;
  var pct = null;
  var finished = false;
  function draw() {
    progress('Compressing and downloading ' + name + ': ' + (pct === null ? '' : pct + '%, ') + fmt(got) + ' received', pct);
  }
  var timer = setInterval(function () {
    api('GET', '/api/zip-progress?id=' + id).then(function (d) {
      if (finished || !d.total) return;
      pct = Math.min(100, Math.floor(d.done * 100 / d.total));
      draw();
    }).catch(function () {});
  }, 500);
  function stop() { finished = true; clearInterval(timer); progress(''); $('zip').disabled = false; }
  $('zip').disabled = true;
  show('');
  draw();
  save('/api/zip?path=' + q(cwd) + '&id=' + id, name, function (n) { got = n; draw(); })
    .then(function () { stop(); show('Downloaded ' + name); })
    .catch(function (e) { stop(); show(e.message, true); });
}

var statusTimer = null;
function codes(h) { return '2xx ' + h.s2xx + ', 3xx ' + h.s3xx + ', 4xx ' + h.s4xx + ', 5xx ' + h.s5xx; }
function loadStats() {
  return api('GET', '/api/stats').then(function (d) {
    var max = 1;
    var day = { views: 0 };
    var week = { views: 0, s2xx: 0, s3xx: 0, s4xx: 0, s5xx: 0 };
    d.hours.forEach(function (h, i) {
      max = Math.max(max, h.views);
      if (i >= d.hours.length - 24) day.views += h.views;
      Object.keys(week).forEach(function (k) { week[k] += h[k]; });
    });
    $('totals').textContent = 'Page views: ' + day.views + ' in 24 h, ' + week.views + ' in 7 days. Responses in 7 days: ' + codes(week) + '.';
    var box = $('chart');
    box.textContent = '';
    d.hours.forEach(function (h) {
      var bar = document.createElement('i');
      bar.style.height = (h.views * 100 / max) + '%';
      bar.title = new Date(h.time).toLocaleString() + ': ' + h.views + ' views, ' + codes(h);
      box.appendChild(bar);
    });
  }).catch(function (e) { show(e.message, true); });
}
var siteUrl = '';
function loadPreview() { $('frame').src = siteUrl; }
function tab(name) {
  var st = name === 'status';
  var pv = name === 'preview';
  var se = name === 'settings';
  var us = name === 'users';
  var ai = name === 'ai';
  var other = st || pv || se || us || ai;
  hideSecrets();
  $('paneStatus').hidden = !st; $('panePreview').hidden = !pv; $('paneSettings').hidden = !se; $('paneUsers').hidden = !us; $('paneAi').hidden = !ai; $('paneFiles').hidden = other;
  $('tabStatus').className = st ? 'on' : ''; $('tabPreview').className = pv ? 'on' : ''; $('tabSettings').className = se ? 'on' : ''; $('tabUsers').className = us ? 'on' : ''; $('tabAi').className = ai ? 'on' : '';
  $('tabFiles').className = other ? '' : 'on';
  document.body.className = pv || ai ? 'wide' : '';
  if (pv) loadPreview();
  if (se) { loadSettings(); if (!$('tabAi').hidden) loadAiSettings().catch(fail); }
  if (us) loadUsers().catch(fail);
  if (ai) Promise.all([loadAi(), loadChat()]).catch(fail);
  clearInterval(statusTimer);
  if (st) { loadStats(); statusTimer = setInterval(loadStats, 30000); }
}
$('tabFiles').onclick = function () { tab('files'); };
$('tabStatus').onclick = function () { tab('status'); };
$('tabPreview').onclick = function () { tab('preview'); };
$('tabSettings').onclick = function () { tab('settings'); };
$('tabUsers').onclick = function () { tab('users'); };
$('tabAi').onclick = function () { tab('ai'); };
$('reload').onclick = loadPreview;
$('zip').onclick = zipDownload;

function when(ms) {
  var d = new Date(ms);
  var p = function (n, w) { return String(n).padStart(w || 2, '0'); };
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds()) + '.' + p(d.getMilliseconds(), 3);
}
function loadSettings() {
  return Promise.all([api('GET', '/api/settings'), api('GET', '/api/versions')]).then(function (r) {
    var s = r[0];
    $('thrOn').checked = s.throttle.enabled;
    $('thrMax').value = s.throttle.perMinute;
    $('thrMax').max = s.maxPerMinute;
    $('keepN').value = s.keepVersions;
    $('keepN').max = s.maxKeep;
    $('verOff').hidden = s.versionsAvailable;
    $('keepN').disabled = $('keepSave').disabled = !s.versionsAvailable;
    var t = $('verList');
    t.textContent = '';
    r[1].versions.forEach(function (v) {
      var tr = document.createElement('tr');
      var a = document.createElement('td');
      a.textContent = when(v.time); a.title = new Date(v.time).toISOString();
      var b = document.createElement('td');
      b.className = 'muted';
      if (v.reason === 'ai') b.textContent = 'before AI changes to ' + (v.file || 'the site');
      else b.textContent = (v.reason === 'restore' ? 'before restoring ' : 'before uploading ') + (v.file || (v.reason === 'restore' ? 'a version' : 'an archive'));
      if (v.reason === 'upload' && v.archiveSize) b.textContent += ' (' + fmt(v.archiveSize) + ')';
      if (v.user) b.textContent += ' by ' + v.user;
      var c = document.createElement('td');
      c.className = 'num'; c.textContent = v.siteBytes ? fmt(v.siteBytes) + ', ' + v.files + ' files' : fmt(v.size); c.title = 'Stored compressed: ' + fmt(v.size);
      var d = document.createElement('td');
      d.className = 'num';
      var btn = document.createElement('button');
      btn.textContent = 'Restore';
      btn.onclick = function () {
        if (!confirm('Replace the whole site with the version from ' + when(v.time) + '? The current site is saved as a new version first.')) return;
        show('Restoring...');
        api('POST', '/api/versions/restore?id=' + q(v.id)).then(function () { cwd = ''; return Promise.all([loadSettings(), go('')]); })
          .then(function () { show('Restored ' + when(v.time)); }).catch(function (e) { show(e.message, true); });
      };
      d.appendChild(btn);
      tr.appendChild(a); tr.appendChild(b); tr.appendChild(c); tr.appendChild(d);
      t.appendChild(tr);
    });
    if (s.versionsAvailable && !r[1].versions.length) {
      var e = document.createElement('tr'); var td = document.createElement('td'); td.className = 'muted'; td.textContent = '(no saved versions)'; e.appendChild(td); t.appendChild(e);
    }
  }).catch(function (e) { show(e.message, true); });
}
function saveSettings(body, okText) {
  show('Working...');
  return api('PUT', '/api/settings', body).then(loadSettings).then(function () { show(okText); }).catch(function (e) { show(e.message, true); });
}
$('thrSave').onclick = function () {
  saveSettings({ throttle: { enabled: $('thrOn').checked, perMinute: Number($('thrMax').value) } }, 'Throttling saved');
};
$('keepSave').onclick = function () { saveSettings({ keepVersions: Number($('keepN').value) }, 'Version setting saved'); };

function fail(e) { show(e.message, true); }

// Generated passwords and tokens are shown once, until the tab changes.
function secret(id, text, value) {
  $(id).textContent = text + ' ';
  var c = document.createElement('code');
  c.textContent = value;
  $(id).appendChild(c);
  $(id).hidden = false;
}
function hideSecrets() {
  ['userSecret', 'tokenSecret'].forEach(function (id) { $(id).textContent = ''; $(id).hidden = true; });
}

// row adds a table row: a name, a note, and buttons given as [text, onclick] pairs.
function row(table, name, note, buttons) {
  var tr = document.createElement('tr');
  var a = document.createElement('td');
  a.textContent = name;
  var b = document.createElement('td');
  b.className = 'muted'; b.textContent = note;
  var c = document.createElement('td');
  c.className = 'act';
  buttons.forEach(function (x) {
    var btn = document.createElement('button');
    btn.textContent = x[0]; btn.onclick = x[1];
    c.appendChild(btn); c.appendChild(document.createTextNode(' '));
  });
  tr.appendChild(a); tr.appendChild(b); tr.appendChild(c);
  table.appendChild(tr);
}

var ai = null; // the pending changes on screen; Accept publishes exactly these
function loadAi() {
  $('aiAccept').disabled = true;
  return api('GET', '/api/ai').then(function (d) {
    ai = d;
    $('aiList').textContent = '';
    d.changes.forEach(function (c) { $('aiList').appendChild(aiChange(c, d.changes.length <= 10)); });
    if (!d.changes.length) $('aiList').textContent = 'No pending changes.';
    $('aiAccept').disabled = sending || !d.changes.length || d.changes.some(function (c) { return c.conflict; });
    $('aiPreview').disabled = !d.changes.length;
    if (!d.changes.length) hidePreview();
    else if (!$('aiShown').hidden && previewRev !== d.rev) return showPreview();
  });
}
var previewRev = ''; // the changes that the preview shows
function hidePreview() { $('aiShown').hidden = true; $('aiFrame').removeAttribute('src'); }
// showPreview opens the home page, or the first changed page if the home page stays the same.
function showPreview() {
  var rev = ai.rev;
  var pages = ai.changes.filter(function (c) { return c.action !== 'delete' && /\.html$/i.test(c.path); }).map(function (c) { return c.path; });
  var page = !pages.length || pages.indexOf('index.html') >= 0 ? '' : pages[0].split('/').map(encodeURIComponent).join('/');
  return api('POST', '/api/ai/preview').then(function (d) {
    previewRev = rev;
    $('aiOpen').href = d.url + page;
    $('aiFrame').src = d.url + page;
    $('aiShown').hidden = false;
  });
}
$('aiPreview').onclick = function () {
  showPreview().then(function () { $('aiShown').scrollIntoView({ behavior: 'smooth' }); }).catch(fail);
};
$('aiHide').onclick = hidePreview;
function aiChange(c, open) {
  var box = document.createElement('details');
  var head = document.createElement('summary');
  var name = document.createElement('b');
  name.textContent = c.path;
  var note = document.createElement('span');
  note.className = 'muted';
  note.textContent = ' ' + { create: 'new file', edit: 'edited', delete: 'deleted' }[c.action] + ', ' + when(c.time).slice(0, 16) + ' by ' + c.user;
  var drop = document.createElement('button');
  drop.textContent = 'Discard';
  drop.onclick = function (ev) {
    ev.preventDefault(); // do not toggle the diff
    if (confirm('Drop the pending change to ' + c.path + '?')) aiAction(api('POST', '/api/ai/reset?path=' + q(c.path)), 'Discarded ' + c.path);
  };
  head.appendChild(name); head.appendChild(note); head.appendChild(drop);
  box.appendChild(head);
  if (c.conflict) {
    var warn = document.createElement('div');
    warn.textContent = 'This file changed on the site in the meantime. Discard this change to accept the others.';
    box.appendChild(warn);
  }
  var body = document.createElement('div');
  body.className = 'diff';
  box.appendChild(body);
  var loaded = false;
  box.ontoggle = function () {
    if (!box.open || loaded) return;
    loaded = true;
    api('GET', '/api/ai/diff?path=' + q(c.path)).then(function (d) { drawDiff(body, d); })
      .catch(function (e) { loaded = false; body.textContent = e.message; });
  };
  box.open = open || c.conflict;
  return box;
}
function drawDiff(body, d) {
  function line(cls, text) {
    var div = document.createElement('div');
    div.className = cls; div.textContent = text;
    body.appendChild(div);
  }
  if (!d.text) line('muted', "The site's file is not text, so there is nothing to compare.");
  else if (!d.hunks.length) line('muted', '(empty file)');
  d.hunks.forEach(function (h) {
    line('muted', 'Line ' + h.newStart);
    h.lines.forEach(function (l) {
      // A changed line ending would be invisible otherwise.
      line({ '+': 'add', '-': 'del', '\\': 'muted' }[l.op] || '', l.op + ' ' + l.text.replace(/\r/g, '\u240d'));
    });
  });
}
function aiAction(request, okText) {
  show('Working...');
  return request.then(loadAi).then(function () { show(okText); })
    .catch(function (e) { return loadAi().catch(function () {}).then(function () { fail(e); }); });
}
$('aiReload').onclick = function () { show(''); loadAi().catch(fail); };
$('aiReset').onclick = function () {
  if (confirm('Drop all pending changes? This cannot be undone.')) aiAction(api('POST', '/api/ai/reset'), 'All pending changes dropped');
};
$('aiAccept').onclick = function () {
  var n = ai.changes.length;
  var undo = ai.canUndo ? 'The current site is saved as a version first.' : 'Version history is off, so this cannot be undone.';
  if (!confirm('Publish ' + n + (n === 1 ? ' change' : ' changes') + ' to the site? ' + undo)) return;
  aiAction(api('POST', '/api/ai/accept?rev=' + q(ai.rev)).then(function () { return go('').catch(function () {}); }), 'The changes are live');
};

var aiSettings = null;
var aiProviders = {
  claude: { name: 'Claude', models: ['claude-opus-5-6', 'claude-sonnet-5-6', 'claude-haiku-5-5'],
    about: 'Everyone who logs in here uses this API key, and its account pays. The files that the AI reads are sent to Anthropic.' },
  gemini: { name: 'Gemini', models: ['gemini-4-hydrogen', 'gemini-helium', 'gemini-4-carbon'],
    about: 'Everyone who logs in here uses this API key. The files that the AI reads are sent to Google, which may use them to improve its products if the key is on the free tier.' },
  ollama: { name: 'Ollama', models: [],
    about: 'Runs on your own computer, so nothing leaves it. The model must support tools. Small models often make mistakes. A larger context fits longer files and chats, but needs more memory.' }
};
// showProvider fills the form with the saved settings of the chosen provider.
function showProvider() {
  var id = $('aiProvider').value;
  var p = aiProviders[id];
  var s = aiSettings[id];
  var local = id === 'ollama';
  $('aiKey').hidden = local;
  $('aiUrl').hidden = $('aiContextBox').hidden = !local;
  $('aiKey').value = '';
  $('aiKey').placeholder = s.keySet ? 'New API key' : p.name + ' API key';
  $('aiKeyRemove').hidden = !s.keySet;
  $('aiModel').value = s.model;
  $('aiModel').placeholder = s.defaultModel || 'Model';
  $('aiUrl').value = s.url || '';
  $('aiContext').value = s.context || '';
  $('aiAbout').textContent = p.about;
  $('aiModels').textContent = '';
  p.models.forEach(function (m) { var o = document.createElement('option'); o.value = m; $('aiModels').appendChild(o); });
}
function showAiSettings(s) {
  aiSettings = s;
  $('aiSettings').hidden = false;
  $('aiKeyState').textContent = s.ready ? 'using ' + aiProviders[s.provider].name + ', ' + s[s.provider].model : 'not set up';
  $('aiProvider').value = s.provider;
  showProvider();
}
function loadAiSettings() { return api('GET', '/api/ai/settings').then(showAiSettings); }
function saveAiSettings(body, okText) {
  if (body.provider !== aiSettings.provider && !confirm('Switch to ' + aiProviders[body.provider].name + '? This starts a new chat.')) return;
  api('PUT', '/api/ai/settings', body).then(function (s) { showAiSettings(s); show(okText); }).catch(fail);
}
$('aiProvider').onchange = showProvider;
$('aiForm').onsubmit = function (ev) {
  ev.preventDefault();
  var body = { provider: $('aiProvider').value, model: $('aiModel').value };
  if (body.provider === 'ollama') { body.url = $('aiUrl').value; body.context = Number($('aiContext').value); }
  else if ($('aiKey').value) body.key = $('aiKey').value;
  saveAiSettings(body, 'AI settings saved');
};
$('aiKeyRemove').onclick = function () {
  if (confirm('Remove the API key? The AI cannot be used with this provider until there is a new one.')) saveAiSettings({ provider: $('aiProvider').value, key: '' }, 'API key removed');
};

var sending = false; // this page waits for an answer of the AI
var chatTimer = null;
function chatBusy(on, text) {
  $('chatSend').hidden = on;
  $('chatStop').hidden = !on;
  $('chatNew').disabled = on;
  $('chatState').textContent = text;
}
function chatLine(l) {
  var box = $('chatLines');
  var last = box.lastElementChild;
  var atEnd = box.scrollHeight - box.scrollTop - box.clientHeight < 40;
  if (l.kind === 'ai' && last && last.className === 'ai') last.textContent += l.text;
  else {
    var div = document.createElement('div');
    div.className = l.kind;
    div.textContent = l.user && l.user !== me.name ? l.user + ': ' + l.text : l.text;
    box.appendChild(div);
  }
  if (atEnd || l.kind === 'user') box.scrollTop = box.scrollHeight;
}
function loadChat() {
  clearTimeout(chatTimer);
  if (sending) return Promise.resolve();
  return Promise.all([api('GET', '/api/ai/chat'), api('GET', '/api/ai/settings')]).then(function (r) {
    if (sending) return;
    $('chatLines').textContent = '';
    r[0].lines.forEach(chatLine);
    $('chatLines').scrollTop = $('chatLines').scrollHeight;
    var s = r[1];
    $('chatSend').disabled = !s.ready;
    $('chatModel').textContent = s.ready ? aiProviders[s.provider].name + ', ' + s[s.provider].model : '';
    chatBusy(r[0].busy, r[0].busy ? 'The AI is working...' : s.ready ? '' : 'Set up the AI in Settings to use the chat.');
    // Someone else's message, or one from before a reload: look again until it is answered.
    if (r[0].busy) chatTimer = setTimeout(function () { if (!$('paneAi').hidden) Promise.all([loadChat(), loadAi()]).catch(fail); }, 3000);
  });
}
function sendChat(text) {
  sending = true;
  show('');
  chatLine({ kind: 'user', text: text });
  chatBusy(true, 'The AI is working...');
  $('aiAccept').disabled = true;
  var summary = '';
  function event(l) {
    if (l.kind === 'done') { summary = l.text; return; }
    chatLine(l);
    if (l.kind === 'tool' && !/^(Read|List)/.test(l.text)) loadAi().catch(function () {});
  }
  return fetch('/api/ai/chat', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ message: text }) }).then(function (r) {
    if (r.status === 401) view('loginForm');
    if (!r.ok) return r.json().then(function (d) { $('chatText').value = text; throw new Error(d.error); });
    var reader = r.body.getReader();
    var decoder = new TextDecoder();
    var buf = '';
    function read() {
      return reader.read().then(function (x) {
        if (x.done) return;
        buf += decoder.decode(x.value, { stream: true });
        var parts = buf.split('\n\n');
        buf = parts.pop();
        parts.forEach(function (p) { if (p.indexOf('data: ') === 0) event(JSON.parse(p.slice(6))); });
        return read();
      });
    }
    return read();
  }).catch(function (e) { chatLine({ kind: 'error', text: e.message }); }).then(function () {
    sending = false;
    chatBusy(false, summary);
    return loadAi();
  }).catch(fail);
}
$('chatForm').onsubmit = function (ev) {
  ev.preventDefault();
  var text = $('chatText').value.trim();
  if (!text || sending || $('chatSend').disabled || $('chatSend').hidden) return;
  $('chatText').value = '';
  sendChat(text);
};
$('chatText').onkeydown = function (ev) {
  // Enter also confirms a word in input methods for Chinese, Japanese and so on.
  if (ev.key === 'Enter' && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); $('chatForm').requestSubmit(); }
};
$('chatStop').onclick = function () { api('POST', '/api/ai/chat/stop').catch(fail); };
$('chatNew').onclick = function () {
  if ($('chatLines').firstChild && !confirm('Start a new chat? The AI forgets this one. Pending changes stay.')) return;
  api('DELETE', '/api/ai/chat').then(loadChat).catch(fail);
};

var me = null;
function day(ms) { return when(ms).slice(0, 10); }
function loadUsers() {
  return Promise.all([api('GET', '/api/users'), api('GET', '/api/tokens')]).then(function (r) {
    $('usersUnsaved').hidden = r[0].saved;
    $('userList').textContent = '';
    r[0].users.forEach(function (u) {
      var self = u.name === me.name;
      var note = 'added ' + day(u.created) + (self ? ', you' : '') + (u.totp ? ', two-factor on' : '') + (u.mustChange ? ', has not chosen a password yet' : '');
      var lostPhone = ['Reset two-factor', function () {
        if (confirm('Turn off two-factor login for ' + u.name + '? Do this if they lost their phone. It logs them out everywhere.')) account(api('POST', '/api/users/reset-totp?name=' + q(u.name)), 'Two-factor login reset for ' + u.name);
      }];
      row($('userList'), u.name, note, self ? [] : (u.totp ? [lostPhone] : []).concat([
        ['Reset password', function () {
          if (!confirm('Give ' + u.name + ' a new password? This logs them out everywhere.')) return;
          account(api('POST', '/api/users/reset?name=' + q(u.name)), 'Password reset', function (d) { newPassword(u.name, d.password); });
        }],
        ['Remove', function () {
          if (confirm('Remove ' + u.name + '? Their sessions and API tokens stop working now.')) account(api('DELETE', '/api/users?name=' + q(u.name)), 'Removed ' + u.name);
        }]
      ]));
      if (self) me.totp = u.totp;
    });
    $('totpAll').checked = r[0].requireTotp;
    $('totpState').textContent = me.totp ? 'on' : 'off';
    $('totpPw').hidden = !me.totp;
    $('totpOff').hidden = !me.totp || r[0].requireTotp;
    $('totpSetup').textContent = me.totp ? 'Use another phone' : 'Set up';
    $('tokenList').textContent = '';
    r[1].tokens.forEach(function (t) {
      row($('tokenList'), t.name, 'created ' + day(t.created), [['Revoke', function () {
        if (confirm('Revoke ' + t.name + '? Scripts that use it stop working now.')) account(api('DELETE', '/api/tokens?id=' + q(t.id)), 'Revoked ' + t.name);
      }]]);
    });
    if (!r[1].tokens.length) row($('tokenList'), '(no tokens)', '', []);
  });
}
function newPassword(name, pw) {
  secret('userSecret', 'Send this password to ' + name + '. It is shown only once, and they choose their own after logging in:', pw);
}
// account finishes a change on the Users tab: reload the lists, then tell the result.
function account(request, okText, then) {
  show('Working...');
  hideSecrets();
  return request.then(function (d) {
    if (then) then(d); // before the reload, which may fail: a secret cannot be fetched again
    return loadUsers();
  }).then(function () { show(okText); }).catch(fail);
}
$('userForm').onsubmit = function (ev) {
  ev.preventDefault();
  var name = $('newUser').value.trim().toLowerCase();
  account(api('POST', '/api/users', { name: name }), 'Added ' + name, function (d) { $('newUser').value = ''; newPassword(name, d.password); });
};
$('tokenForm').onsubmit = function (ev) {
  ev.preventDefault();
  var name = $('newToken').value.trim();
  account(api('POST', '/api/tokens', { name: name }), 'Created ' + name, function (d) {
    $('newToken').value = '';
    secret('tokenSecret', 'Copy this token now, it is shown only once:', d.token);
  });
};
function setPassword(current, a, b) {
  if (a.value !== b.value) return Promise.reject(new Error('the two new passwords differ'));
  return api('POST', '/api/password', { current: current, password: a.value }).then(function () { a.value = b.value = ''; });
}
$('pwForm').onsubmit = function (ev) {
  ev.preventDefault();
  setPassword($('curPw').value, $('newPw'), $('newPw2')).then(function () { $('curPw').value = ''; show('Password changed'); }).catch(fail);
};
$('firstForm').onsubmit = function (ev) {
  ev.preventDefault();
  setPassword('', $('firstPw'), $('firstPw2')).then(function () { show(''); return start(); }).catch(fail);
};

function setupTotp(password) {
  return api('POST', '/api/totp/setup', { password: password }).then(function (d) {
    $('totpPw').value = '';
    // The light border of 4 modules is part of a QR code.
    $('totpQr').setAttribute('viewBox', '0 0 ' + (d.qrSize + 8) + ' ' + (d.qrSize + 8));
    var path = $('totpQr').querySelector('path');
    path.setAttribute('d', d.qr);
    path.setAttribute('transform', 'translate(4 4)');
    $('totpKey').textContent = d.secret.replace(/(.{4})(?=.)/g, '$1 ');
    $('totpCancel').hidden = me.mustSetUpTotp;
    show(me.mustSetUpTotp ? 'All users here must use two-factor login.' : '');
    view('totpForm');
    $('totpCode').focus();
  });
}
$('totpBar').onsubmit = function (ev) { ev.preventDefault(); setupTotp($('totpPw').value).catch(fail); };
$('totpOff').onclick = function () {
  account(api('DELETE', '/api/totp', { password: $('totpPw').value }), 'Two-factor login is off', function () { $('totpPw').value = ''; });
};
$('totpCancel').onclick = function () { show(''); view('app'); };
$('totpForm').onsubmit = function (ev) {
  ev.preventDefault();
  api('POST', '/api/totp', { code: $('totpCode').value }).then(function () {
    if (me.mustSetUpTotp) return start();
    view('app');
    return loadUsers();
  }).then(function () { show('Two-factor login is on'); }).catch(fail);
};
$('totpAll').onchange = function () {
  var on = $('totpAll').checked;
  api('POST', '/api/users/require-totp', { on: on }).then(loadUsers).then(function () {
    show(on ? 'All users must now use two-factor login' : 'Two-factor login is now optional');
  }).catch(function (e) { $('totpAll').checked = !on; fail(e); });
};
function askCode(on) { $('code').hidden = !on; $('code').value = ''; }

function start() {
  return api('GET', '/api/me').then(function (m) {
    me = m;
    $('whoami').textContent = m.name;
    if (m.mustChange) { view('firstForm'); return; }
    if (m.mustSetUpTotp) return setupTotp('');
    return openApp();
  });
}
function openApp() {
  return Promise.all([api('GET', '/api/info'), api('GET', '/api/ai').catch(function () { return { available: true }; })]).then(function (r) {
    var i = r[0];
    $('tabAi').hidden = !r[1].available;
    $('info').textContent = 'Site on port ' + i.sitePort + ' - content dir ' + i.siteDir;
    siteUrl = i.publicUrl || location.protocol + '//' + location.hostname + ':' + i.sitePort + '/';
    $('siteLink').href = siteUrl;
    view('app');
    tab('files');
    return go('');
  });
}

$('loginForm').onsubmit = function (ev) {
  ev.preventDefault();
  show('');
  api('POST', '/api/login', { username: $('username').value, password: $('password').value, code: $('code').hidden ? '' : $('code').value })
    .then(start)
    .catch(function (e) {
      if (e.needCode) { askCode(true); $('code').focus(); }
      show(e.message, !e.needCode);
    });
};
$('logout').onclick = function () { api('POST', '/api/logout').then(function () { view('loginForm'); show(''); }); };
$('up').onclick = function () { go(cwd.split('/').slice(0, -1).join('/')).catch(function (e) { show(e.message, true); }); };
$('mkdir').onclick = function () {
  var n = prompt('Folder name');
  if (n) run(function () { return api('POST', '/api/mkdir?path=' + q(join(cwd, n))); }, 'Created ' + n);
};
$('archive').onchange = function () {
  var f = $('archive').files[0];
  $('archive').value = '';
  if (f) run(function () { return api('POST', '/api/extract?path=' + q(cwd) + ($('strip').checked ? '&strip=1' : '') + '&name=' + q(f.name) + '&size=' + f.size, f, 'application/octet-stream'); }, 'Extracted ' + f.name);
};

start().catch(function () { view('loginForm'); });
