function selectTab(name, updateHash) {
  var panel = document.getElementById('panel-' + name);
  var tab = document.getElementById('tab-' + name);
  if (!panel || !tab) return;
  document.querySelectorAll('.tab-panel').forEach(function(p) {
    var active = p === panel;
    p.classList.toggle('active', active);
    p.hidden = !active;
  });
  document.querySelectorAll('.tab').forEach(function(t) {
    var active = t === tab;
    t.classList.toggle('active', active);
    t.setAttribute('aria-selected', active ? 'true' : 'false');
    t.setAttribute('tabindex', active ? '0' : '-1');
  });
  var strip = tab.parentElement;
  if (tab.offsetLeft < strip.scrollLeft || tab.offsetLeft + tab.offsetWidth > strip.scrollLeft + strip.clientWidth) {
    strip.scrollLeft = tab.offsetLeft - (strip.clientWidth - tab.offsetWidth) / 2;
  }
  if (updateHash !== false && history.replaceState) history.replaceState(null, '', '#' + name);
}
function initialTab() {
  var name = location.hash.replace(/^#/, '');
  if (!document.getElementById('tab-' + name)) name = 'overview';
  selectTab(name, false);
}

function openModal(id) {
  var m = document.getElementById(id);
  if (!m) return;
  m.showModal();
  if (id === 'insights-modal') {
    var sel = document.getElementById('insight-band');
    if (sel) { sel.value = 'all'; filterInsights('all'); } // reopen starts unfiltered
  }
}

function insightBandMatch(selected, rowBand) {
  return selected === 'all' || selected === rowBand;
}
// filterInsights shows only rows in the chosen confidence band, then rescales each
// explainer group's count and bar to the visible rows and hides emptied groups.
function filterInsights(band) {
  var modal = document.getElementById('insights-modal');
  if (!modal) return;
  var groups = modal.querySelectorAll('.insight-group');
  var visibleCounts = [];
  var maxVisible = 1;
  groups.forEach(function (g) {
    var n = 0;
    g.querySelectorAll('tbody tr').forEach(function (r) {
      var show = insightBandMatch(band, r.getAttribute('data-band'));
      r.style.display = show ? '' : 'none';
      if (show) n++;
    });
    visibleCounts.push(n);
    if (n > maxVisible) maxVisible = n;
  });
  var total = 0;
  groups.forEach(function (g, i) {
    var n = visibleCounts[i];
    g.style.display = n ? '' : 'none';
    var count = g.querySelector('.ig-count');
    if (count) count.textContent = n;
    var bar = g.querySelector('.bar-fill');
    if (bar) bar.style.width = Math.round(n / maxVisible * 100) + '%';
    total += n;
  });
  var shown = document.getElementById('insight-shown');
  if (shown) shown.textContent = total;
}
// toggleEdgesView flips the Cross-repo edges modal between the node-link diagram
// and the consumer→provider table, updating the header toggle's icon and state.
function toggleEdgesView() {
  var diagram = document.getElementById('edges-diagram');
  var table = document.getElementById('edges-table');
  var btn = document.getElementById('edges-view-toggle');
  if (!diagram || !table) return;
  var showTable = !diagram.hidden; // diagram currently visible → switch to table
  diagram.hidden = showTable;
  table.hidden = !showTable;
  if (btn) {
    btn.setAttribute('aria-pressed', showTable ? 'false' : 'true');
    btn.setAttribute('aria-label', showTable ? 'Switch to diagram view' : 'Switch to table view');
    var toTable = btn.querySelector('.vt-to-table');
    var toDiagram = btn.querySelector('.vt-to-diagram');
    if (toTable) toTable.hidden = showTable;
    if (toDiagram) toDiagram.hidden = !showTable;
  }
}
function graphNodes() { return Array.prototype.slice.call(document.querySelectorAll('.module-node')); }
function graphEdges() { return Array.prototype.slice.call(document.querySelectorAll('.module-edge')); }
function clearGraphFocus() {
  graphNodes().forEach(function(n) { n.classList.remove('active', 'dim'); });
  graphEdges().forEach(function(e) { e.classList.remove('active', 'dim'); });
}
function resetInspectorContent() {
  ['module-detail-name', 'module-detail-file', 'module-detail-in', 'module-detail-out'].forEach(function(id) {
    var field = document.getElementById(id);
    if (field) field.textContent = '';
  });
  var members = document.getElementById('module-detail-members');
  if (members) {
    members.innerHTML = '';
    members.hidden = true;
  }
}
function openInspector() {
  resetInspectorContent();
  var empty = document.getElementById('inspector-empty');
  var detail = document.getElementById('module-detail');
  var clearBtn = document.getElementById('inspector-clear');
  if (empty) empty.hidden = true;
  if (detail) detail.classList.add('open');
  if (clearBtn) clearBtn.hidden = false;
  return detail;
}
function clearInspector() {
  clearGraphFocus();
  resetInspectorContent();
  document.querySelectorAll('.finding-button').forEach(function(b) { b.classList.remove('active'); });
  var detail = document.getElementById('module-detail');
  var empty = document.getElementById('inspector-empty');
  var clearBtn = document.getElementById('inspector-clear');
  if (detail) detail.classList.remove('open');
  if (empty) empty.hidden = false;
  if (clearBtn) clearBtn.hidden = true;
}
function toggleGraphFit(button) {
  var canvas = document.querySelector('.graph-canvas');
  if (!canvas) return;
  var fit = canvas.classList.toggle('fit');
  button.setAttribute('aria-pressed', fit ? 'true' : 'false');
  button.textContent = fit ? 'Readable size' : 'Fit view';
}
function selectModule(node) {
  clearGraphFocus();
  var id = node.getAttribute('data-id');
  var related = {};
  related[id] = true;
  graphEdges().forEach(function(e) {
    var connected = e.getAttribute('data-source') === id || e.getAttribute('data-target') === id;
    e.classList.toggle('active', connected);
    e.classList.toggle('dim', !connected);
    if (connected) { related[e.getAttribute('data-source')] = true; related[e.getAttribute('data-target')] = true; }
  });
  graphNodes().forEach(function(n) {
    n.classList.toggle('active', n === node);
    n.classList.toggle('dim', !related[n.getAttribute('data-id')]);
  });
  var detail = openInspector();
  if (detail) {
    document.getElementById('module-detail-name').textContent = node.getAttribute('data-name');
    document.getElementById('module-detail-file').textContent = node.getAttribute('data-file') || '';
    document.getElementById('module-detail-in').textContent = node.getAttribute('data-in') + ' consumer modules';
    document.getElementById('module-detail-out').textContent = node.getAttribute('data-out') + ' dependency modules';
  }
  var membersBox = document.getElementById('module-detail-members');
  if (membersBox) {
    var membersAttr = node.getAttribute('data-members');
    membersBox.innerHTML = '';
    membersBox.hidden = !membersAttr;
    if (membersAttr) {
      var hint = document.createElement('p');
      hint.className = 'note';
      hint.style.width = '100%';
      hint.style.margin = '0 0 .1rem';
      hint.textContent = 'These modules import each other in a cycle. Click one to explore just that module:';
      membersBox.appendChild(hint);
      membersAttr.split('|').forEach(function(name) {
        var btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'count-link';
        btn.textContent = name;
        btn.onclick = function() { window.location.assign('/?module=' + encodeURIComponent(name) + '#architecture'); };
        membersBox.appendChild(btn);
      });
    }
  }
}
function selectDependency(hit) {
  clearGraphFocus();
  var source = hit.getAttribute('data-source');
  var target = hit.getAttribute('data-target');
  graphNodes().forEach(function(n) {
    var connected = n.getAttribute('data-id') === source || n.getAttribute('data-id') === target;
    n.classList.toggle('active', connected);
    n.classList.toggle('dim', !connected);
  });
  graphEdges().forEach(function(e) {
    var selected = e.getAttribute('data-source') === source && e.getAttribute('data-target') === target;
    e.classList.toggle('active', selected);
    e.classList.toggle('dim', !selected);
  });
  var detail = openInspector();
  if (!detail) return;
  document.getElementById('module-detail-name').textContent = hit.getAttribute('data-source-name') + ' → ' + hit.getAttribute('data-target-name');
  var sourceFile = hit.getAttribute('data-source-file') || 'source file unavailable';
  var targetFile = hit.getAttribute('data-target-file') || 'target file unavailable';
  document.getElementById('module-detail-file').textContent = sourceFile + ' → ' + targetFile;
  document.getElementById('module-detail-in').textContent = hit.getAttribute('data-kind');
  document.getElementById('module-detail-out').textContent = 'module-level evidence';
}
function focusModule(id) {
  var node = document.querySelector('.module-node[data-id="' + (window.CSS && CSS.escape ? CSS.escape(id) : id) + '"]');
  if (!node) return;
  selectModule(node);
  var canvas = node.closest('.graph-canvas');
  if (canvas) canvas.scrollIntoView({behavior: 'smooth', block: 'center'});
}
function filterModules(query) {
  clearGraphFocus();
  query = (query || '').trim().toLowerCase();
  graphNodes().forEach(function(n) {
    var match = !query || (n.getAttribute('data-name') || '').toLowerCase().indexOf(query) !== -1 || (n.getAttribute('data-file') || '').toLowerCase().indexOf(query) !== -1;
    n.classList.toggle('dim', !match);
  });
  if (query) graphEdges().forEach(function(e) { e.classList.add('dim'); });
}
function selectFinding(button) {
  document.querySelectorAll('.finding-button').forEach(function(b) { b.classList.toggle('active', b === button); });
  clearGraphFocus();
  var evidence = (button.getAttribute('data-evidence') || '').toLowerCase();
	showFindingInspector(button);
  if (!evidence) return;
  var matches = {};
  graphNodes().forEach(function(n) {
    var name = (n.getAttribute('data-name') || '').toLowerCase();
    var file = (n.getAttribute('data-file') || '').toLowerCase();
    var match = (name && evidence.indexOf(name) !== -1) || (file && evidence.indexOf(file) !== -1) || (file && file.indexOf(evidence) !== -1);
    n.classList.toggle('active', match);
    n.classList.toggle('dim', !match);
    if (match) matches[n.getAttribute('data-id')] = true;
  });
	var matchedVisible = Object.keys(matches).length > 0;
	if (!matchedVisible) {
	  var bestModule = '';
	  document.querySelectorAll('#all-modules option').forEach(function(option) {
	    var moduleName = (option.value || '').toLowerCase();
	    var belongsToModule = evidence === moduleName || evidence.indexOf(moduleName + '/') === 0;
	    if (belongsToModule && moduleName.length > bestModule.length) bestModule = option.value;
	  });
	  if (bestModule) {
	    try {
	      sessionStorage.setItem('enola-selected-finding', JSON.stringify({
	        title: button.getAttribute('data-title') || '',
	        confidence: button.getAttribute('data-confidence') || '',
	        evidence: button.getAttribute('data-evidence') || ''
	      }));
	    } catch (_) {}
	    window.location.assign('/?module=' + encodeURIComponent(bestModule) + '#architecture');
	    return;
	  }
	}
  graphEdges().forEach(function(e) {
    var active = matches[e.getAttribute('data-source')] || matches[e.getAttribute('data-target')];
    e.classList.toggle('active', !!active);
    e.classList.toggle('dim', !active);
  });
}
function showFindingInspector(button) {
  showFindingDetails({
    title: button.getAttribute('data-title') || button.textContent.trim(),
    confidence: button.getAttribute('data-confidence') || '',
    evidence: button.getAttribute('data-evidence') || ''
  });
}
function showFindingDetails(finding) {
  var detail = openInspector();
  if (!detail) return;
  var symbolLevel = (finding.title || '').toLowerCase().indexOf('symbol') !== -1;
  document.getElementById('module-detail-name').textContent = finding.title || 'Selected finding';
  document.getElementById('module-detail-file').textContent = finding.evidence || 'No file evidence';
  document.getElementById('module-detail-in').textContent = (finding.confidence ? finding.confidence + '% · ' : '') + (symbolLevel ? 'symbol-level finding' : 'finding');
  document.getElementById('module-detail-out').textContent = 'Map shows module imports';
}
function restoreFindingInspector() {
  try {
    var raw = sessionStorage.getItem('enola-selected-finding');
    if (!raw) return;
    sessionStorage.removeItem('enola-selected-finding');
    showFindingDetails(JSON.parse(raw));
  } catch (_) {}
}
// selectMetricRepo filters the Package Metrics modal to one repository: it shows
// only that repo's table rows and scatter points and swaps the aggregate cards +
// legend counts from the server-embedded per-repo map (window.METRIC_AGG).
function selectMetricRepo(repo) {
  var modal = document.getElementById('package-metrics-modal');
  if (!modal) return;
  modal.querySelectorAll('tbody tr[data-repo]').forEach(function (r) {
    r.style.display = r.getAttribute('data-repo') === repo ? '' : 'none';
  });
  modal.querySelectorAll('.metric-scatter circle[data-repo]').forEach(function (c) {
    c.style.display = c.getAttribute('data-repo') === repo ? '' : 'none';
  });
  var a = (window.METRIC_AGG || {})[repo];
  if (!a) return;
  modal.querySelectorAll('[data-agg]').forEach(function (el) {
    var key = el.getAttribute('data-agg');
    if (a[key] !== undefined) el.textContent = a[key];
  });
}
document.addEventListener('keydown', function (e) {
  // Cycle through the visible controls even when a confidence filter hides groups.
  if (e.key === 'Tab' && e.target.closest('dialog[open]')) {
    var dialog = e.target.closest('dialog');
    var controls = Array.from(dialog.querySelectorAll('button:enabled, select:enabled, summary, a[href]'))
      .filter(function (control) { return control.getClientRects().length > 0; });
    var first = controls[0];
    var last = controls[controls.length - 1];
    if (e.shiftKey && e.target === first || !e.shiftKey && e.target === last) {
      e.preventDefault();
      (e.shiftKey ? last : first).focus();
    }
  }
  if ((e.key === 'ArrowLeft' || e.key === 'ArrowRight') && document.activeElement.classList.contains('tab')) {
    var tabs = Array.prototype.slice.call(document.querySelectorAll('.tab'));
    var current = tabs.indexOf(document.activeElement);
    var next = (current + (e.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
    tabs[next].focus();
    selectTab(tabs[next].getAttribute('data-tab'));
  }
});
window.addEventListener('hashchange', initialTab);
initialTab();
restoreFindingInspector();
