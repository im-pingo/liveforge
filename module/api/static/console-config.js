var sourceWritable = false;
var configEditorRevision = 0;
var configEditorBaseline = "";
var configEditorBaselineRevision = null;
var configServerDocument = null;
var configDocumentCache = null;
var configDocumentKey = null;
var configSchemaPromise = null;
var configRefreshSequence = 0;
var configPendingWrite = null;
var configApplyInFlight = false;
var configSchemaData = {};
var configCommonText = null;
var configCommonDocument = null;
var configHistoryEntry = null;
var configHistorySequence = 0;

function hasConfigDraft() {
  return document.getElementById("config-editor").value !== configEditorBaseline;
}


function updateConfigEditorControls() {
  var canOperate = sourceWritable && canManage("operator");
  document.getElementById("config-editor").readOnly = !canOperate;
  document.getElementById("config-apply").disabled = !canOperate || configApplyInFlight;
  document.getElementById("config-validate").disabled = !canManage("viewer");
  document.getElementById("config-discard").disabled = !hasConfigDraft() || configServerDocument === null || configApplyInFlight;
  document.getElementById("config-draft-state").textContent = consoleText(configApplyInFlight ? "Applying" : (hasConfigDraft() ? "Unsaved changes" : ""));
  document.getElementById("config-rollback").disabled = !canOperate || configApplyInFlight || !configHistoryEntry;
  syncCommonConfigControls();
}

function configStatusDocumentKey(data) {
  return JSON.stringify([data.source || "", data.document_revision || "", data.active_hash || "", data.active_version || "", data.pending_restart || []]);
}

function loadConfigSchema() {
  if (!configSchemaPromise) {
    configSchemaPromise = apiFetch("/api/v1/server/config/schema").catch(function(err) {
      configSchemaPromise = null;
      throw err;
    });
  }
  return configSchemaPromise;
}

function discardConfigEditor() {
  if (!hasConfigDraft() || configServerDocument === null || configApplyInFlight) return;
  showModal("Discard configuration changes", "Replace the local draft with the latest desired source document?", function() {
    if (configServerDocument === null || configApplyInFlight) return;
    var editor = document.getElementById("config-editor");
    editor.value = configServerDocument;
    configEditorBaseline = editor.value;
    configEditorBaselineRevision = configPendingWrite ? configPendingWrite.revision : (configDocumentCache && configDocumentCache.document_revision);
    configEditorRevision++;
    updateConfigEditorControls();
    modalReturnFocus = editor;
    modalReturnFocusIdentity = captureModalFocusIdentity(editor);
  });
}

function refreshRuntimeConfig(signal, options) {
  clearManagementError("config");
  options = options || {};
  var sequence = ++configRefreshSequence;
  var editorRevision = configEditorRevision;
  var editor = document.getElementById("config-editor");
  return Promise.all([
    apiFetch("/api/v1/server/config", { signal: signal }),
    loadConfigSchema()
  ]).then(function(results) {
    if (sequence !== configRefreshSequence || (signal && signal.aborted)) return null;
    var data = results[0] || {};
    var key = configStatusDocumentKey(data);
    var documentRequest = !options.forceDocument && configDocumentCache && key === configDocumentKey
      ? Promise.resolve(configDocumentCache)
      : apiFetch("/api/v1/server/config/document", { signal: signal });
    return documentRequest.then(function(documentData) {
      return {data:data, documentData:documentData || {}, schemaData:results[1] || {}, key:key};
    });
  }).then(function(results) {
    if (!results || sequence !== configRefreshSequence || (signal && signal.aborted)) return;
    var data = results.data;
    var documentData = results.documentData;
    var schemaData = results.schemaData;
    configSchemaData = schemaData;
    configDocumentCache = documentData;
    configDocumentKey = results.key;
    document.getElementById("config-enabled").textContent = consoleText(data.enabled ? "Active" : "Disabled");
    document.getElementById("config-enabled").className = "stat-value " + (data.enabled ? "health-good" : "");
    document.getElementById("config-source").textContent = data.source || "-";
    document.getElementById("config-version").textContent = data.active_version || "-";
    document.getElementById("config-failures").textContent = data.consecutive_failures || 0;
    document.getElementById("config-hash").textContent = data.active_hash || "-";
    document.getElementById("config-last-success").textContent = formatDate(data.last_success);
    document.getElementById("config-last-attempt").textContent = formatDate(data.last_attempt);
    document.getElementById("config-callback-failures").textContent = (data.callback_failures || 0) + " / dropped " + (data.dropped_callbacks || 0);
    document.getElementById("config-change-counts").textContent = (data.config_changes_accepted || 0) + " / " + (data.config_changes_rejected || 0);
    document.getElementById("config-apply-failures").textContent = data.config_changes_application_failed || 0;
    var pending = data.pending_restart || [];
    document.getElementById("config-pending-count").textContent = pending.length;
    document.getElementById("config-pending").innerHTML = pending.length
      ? pending.map(function(path) { return '<span class="ops-chip">' + esc(path) + "</span>"; }).join("")
      : '<span class="ops-field-label">' + consoleText("None") + '</span>';
    var desiredDocument = documentData.desired_document || documentData.effective_document || JSON.stringify(documentData.desired || documentData.effective || {}, null, 2);
    // A response already in flight at Apply may still contain the pre-write document.
    if (configPendingWrite) {
      if (desiredDocument === configPendingWrite.document || (documentData.document_revision &&
          (documentData.document_revision === configPendingWrite.revision || documentData.document_revision !== configPendingWrite.previousRevision))) {
        configPendingWrite = null;
      } else {
        desiredDocument = configPendingWrite.document;
      }
    }
    configServerDocument = desiredDocument;
    if (!hasConfigDraft() && configEditorRevision === editorRevision && document.activeElement !== editor) {
      editor.value = desiredDocument;
      configEditorBaseline = editor.value;
      configEditorBaselineRevision = configPendingWrite ? configPendingWrite.revision : documentData.document_revision;
    }
    sourceWritable = !!documentData.writable;
    document.getElementById("config-source-writable").textContent = consoleText(documentData.writable ? "Writable source" : "Read-only source");
    document.getElementById("config-effective-state").textContent = consoleText(pending.length ? "Applied; restart pending" : "Applied");
    document.getElementById("config-effective-document").textContent = documentData.effective_document || JSON.stringify(documentData.effective || {}, null, 2);
    document.getElementById("config-source-kind").textContent = documentData.source_details && documentData.source_details.kind ? documentData.source_details.kind : (data.source || "-");
    document.getElementById("config-source-details").textContent = JSON.stringify(documentData.source_details || {}, null, 2);
    document.getElementById("config-schema-version").textContent = schemaData.$id || "JSON Schema";
    document.getElementById("config-schema").textContent = JSON.stringify(schemaData, null, 2);
    if (data.last_error) showManagementError("config", new Error(data.last_error));
    var button = document.getElementById("config-refresh");
    button.disabled = !data.enabled || !canManage("operator");
    updateConfigEditorControls();
  }).catch(function(err) {
    if (sequence !== configRefreshSequence || (signal && signal.aborted) || (err && err.name === "AbortError")) return;
    sourceWritable = false;
    updateConfigEditorControls();
    showManagementError("config", err);
  });
}

function validateConfigEditor() {
  clearManagementError("config");
  return apiFetch("/api/v1/server/config/validate", {
    method: "POST",
    headers: {"Content-Type": "application/yaml"},
    body: document.getElementById("config-editor").value
  }).then(function() {
    showToast("Configuration is valid");
  }).catch(function(err) { showManagementError("config", err); });
}

function applyConfigEditor() {
  if (!sourceWritable || !canManage("operator") || configApplyInFlight) return Promise.resolve();
  compareConfigEditor();
  showModal("Apply configuration", "Write the complete configuration document and schedule a refresh?", function() {
    if (!sourceWritable || !canManage("operator") || configApplyInFlight) return Promise.resolve();
    var editor = document.getElementById("config-editor");
    var submittedDocument = editor.value;
    var submittedRevision = configEditorRevision;
    var previousRevision = configDocumentCache && configDocumentCache.document_revision;
    var headers = {"Content-Type": "application/yaml"};
    if (configEditorBaselineRevision) headers["If-Match"] = '"' + configEditorBaselineRevision + '"';
    configApplyInFlight = true;
    updateConfigEditorControls();
    return apiFetch("/api/v1/server/config/apply", {
      method: "POST",
      headers: headers,
      body: submittedDocument
    }).then(function(result) {
      configRefreshSequence++;
      configEditorBaseline = submittedDocument;
      configEditorBaselineRevision = result && result.document_revision;
      configServerDocument = submittedDocument;
      configPendingWrite = {document:submittedDocument, revision:result && result.document_revision, previousRevision:previousRevision};
      if (configEditorRevision === submittedRevision) editor.value = submittedDocument;
      showToast("Configuration written; refresh scheduled");
      return refreshRuntimeConfig(undefined, {forceDocument:true});
    }).catch(function(err) { showManagementError("config", err); }).finally(function() {
      configApplyInFlight = false;
      updateConfigEditorControls();
    });
  });
}

function parseConfigDocument(text) {
  var doc = LiveForgeYAML.parseDocument(text, {uniqueKeys:true});
  if (doc.errors.length || !LiveForgeYAML.isMap(doc.contents)) throw new Error("Invalid YAML");
  return doc;
}

function syncCommonConfigControls() {
  var text = document.getElementById("config-editor").value;
  if (text !== configCommonText) {
    configCommonText = text;
    try { configCommonDocument = parseConfigDocument(text); } catch (_) { configCommonDocument = null; }
  }
  document.getElementById("config-common-state").textContent = text && !configCommonDocument ? consoleText("Invalid YAML") : "";
  document.querySelectorAll("[data-config-path]").forEach(function(input) {
    input.disabled = !configCommonDocument || !sourceWritable || !canManage("operator");
    if (!configCommonDocument || document.activeElement === input) return;
    var value = configCommonDocument.getIn(input.dataset.configPath.split("."));
    if (input.type === "checkbox") input.checked = value === true;
    else input.value = typeof value === "string" || typeof value === "number" ? value : "";
  });
  renderConfigNotifyEndpoints();
}

function changeCommonConfig(input) {
  if (input.disabled || input.readOnly || !sourceWritable || !canManage("operator")) return;
  var value = input.type === "checkbox" ? input.checked : input.value;
  if (input.type === "number") {
    if (!input.value || !input.checkValidity() || !Number.isSafeInteger(Number(input.value))) { input.reportValidity(); return; }
    value = Number(input.value);
  }
  var editor = document.getElementById("config-editor");
  try {
    var doc = parseConfigDocument(editor.value);
    doc.setIn(input.dataset.configPath.split("."), value);
    editor.value = doc.toString();
    editor.dispatchEvent(new Event("input"));
  } catch (_) {
    document.getElementById("config-common-state").textContent = consoleText("Invalid YAML");
  }
}

function configRedactionSchema(schema) {
  for (var i = 0; schema && schema.$ref && i < 8; i++) {
    if (!schema.$ref.startsWith("#/$defs/")) return {};
    var original = schema;
    schema = Object.assign({}, (configSchemaData.$defs || {})[schema.$ref.slice(8)], original);
    delete schema.$ref;
  }
  return schema || {};
}

function configSensitiveKey(key) {
  return /password|passwd|passphrase|token|secret|credential|api_?key|private_?key|key_file/i.test(key || "");
}

function configIdentityKey(key) {
  return ["id", "name", "username", "channel_id", "device_id"].indexOf(key) >= 0;
}

// Mark sensitive scalar values before walking aliases at their public paths.
function collectConfigSecrets(value, schema, key, state, sensitive) {
  if (++state.nodes > 20000 || state.depth > 64) throw new Error("Comparison unavailable");
  schema = configRedactionSchema(schema);
  sensitive = sensitive || schema["x-liveforge-secret"] || configSensitiveKey(key);
  if (value && typeof value === "object") {
    state.depth++;
    Object.keys(value).forEach(function(name) { collectConfigSecrets(value[name], Array.isArray(value) ? schema.items : (schema.properties || {})[name], name, state, sensitive && !configIdentityKey(name)); });
    state.depth--;
  } else if (sensitive && value !== null && value !== undefined && value !== "") {
    state.secrets.add(value);
  }
}

function redactConfigSecretTree(value, state) {
  if (++state.nodes > 20000 || state.depth > 64) throw new Error("Comparison unavailable");
  if (value && typeof value === "object") {
    state.depth++;
    var clean = Array.isArray(value) ? [] : Object.create(null);
    Object.keys(value).forEach(function(key) {
      clean[key] = configIdentityKey(key) ? redactConfigValue(value[key], {}, key, state) : redactConfigSecretTree(value[key], state);
    });
    state.depth--;
    return clean;
  }
  return state.draft && value !== "[REDACTED]" && value !== null && value !== "" ? "[REDACTED: supplied]" : "[REDACTED]";
}

function redactConfigValue(value, schema, key, state) {
  if (++state.nodes > 20000 || state.depth > 64) throw new Error("Comparison unavailable");
  schema = configRedactionSchema(schema);
  if (schema["x-liveforge-secret"] || configSensitiveKey(key) || state.secrets.has(value)) return redactConfigSecretTree(value, state);
  if (value && typeof value === "object") {
    state.depth++;
    var clean = Array.isArray(value) ? [] : Object.create(null);
    Object.keys(value).forEach(function(name) {
      clean[name] = redactConfigValue(value[name], Array.isArray(value) ? schema.items : (schema.properties || {})[name], name, state);
    });
    state.depth--;
    return clean;
  }
  if (typeof value === "string") {
    if (/^[a-z][a-z0-9+.-]*:\/\//i.test(value)) {
      try {
        var url = new URL(value);
        var maskedPath = /^\/__liveforge_redacted_path__\/[a-f0-9]{32}$/.test(url.pathname);
        var supplied = state.draft && ((url.username && url.username !== "REDACTED") || url.password ||
          (url.search && url.search !== "?__liveforge_redacted__=1") || url.hash ||
          (url.pathname !== "/" && !maskedPath));
        return url.protocol + "//" + url.host + (maskedPath ? url.pathname : url.pathname === "/" ? "/" : "/[REDACTED]") + (supplied ? " [REDACTED: supplied]" : "");
      }
      catch (_) { return "[REDACTED]"; }
    }
    if (/(?:url|uri|endpoint|address)$/i.test(key || "") && (value.indexOf("@") >= 0 || value.indexOf("?") >= 0 || value.indexOf("#") >= 0)) return "[REDACTED]";
  }
  return value;
}

function redactedConfigValue(text, draft) {
  var doc = parseConfigDocument(text);
  var value = doc.toJS({maxAliasCount:50});
  var state = {nodes:0, depth:0, secrets:new Set(), draft:!!draft};
  collectConfigSecrets(value, configSchemaData, "", state, false);
  state.nodes = 0;
  return redactConfigValue(value, configSchemaData, "", state);
}

function configChangedValues(before, after, path, changes) {
  if (JSON.stringify(before) === JSON.stringify(after)) return;
  var beforeMap = before && typeof before === "object" && !Array.isArray(before);
  var afterMap = after && typeof after === "object" && !Array.isArray(after);
  var keys = Array.from(new Set(Object.keys(beforeMap ? before : {}).concat(Object.keys(afterMap ? after : {})))).sort();
  if ((beforeMap || before == null) && (afterMap || after == null) && keys.length) {
    before = before || {}; after = after || {};
    keys.forEach(function(key) {
      configChangedValues(before[key], after[key], path.concat(key), changes);
    });
  } else {
    changes.push({path:path, before:before, after:after});
  }
}

function configReloadImpact(path) {
  var schema = configRedactionSchema(configSchemaData), impact = schema["x-liveforge-reload"];
  for (var i = 0; i < path.length; i++) {
    if (!schema.properties || !Object.prototype.hasOwnProperty.call(schema.properties, path[i])) return "";
    schema = configRedactionSchema(schema.properties[path[i]]);
    impact = schema["x-liveforge-reload"] || impact;
  }
  return {immutable:"Immutable", restart_required:"Restart required", hot_reload:"Hot reload"}[impact] || "";
}

function compareConfigEditor() {
  var baseline = document.getElementById("config-compare-source").value;
  var before = baseline === "history" ? configHistoryEntry && configHistoryEntry.document : baseline === "desired" ? configServerDocument : configDocumentCache && configDocumentCache.effective_document;
  var beforePane = document.getElementById("config-diff-before");
  var afterPane = document.getElementById("config-diff-after");
  var summary = document.getElementById("config-diff-summary");
  document.getElementById("config-comparison").hidden = false;
  beforePane.textContent = "";
  afterPane.textContent = "";
  try {
    if (!before) throw new Error("Comparison unavailable");
    var changes = [];
    configChangedValues(redactedConfigValue(before), redactedConfigValue(document.getElementById("config-editor").value, true), [], changes);
    summary.textContent = consoleText(changes.length ? "Redacted configuration changes" : "No configuration changes") + (changes.length ? " (" + changes.length + ")" : "");
    ["before", "after"].forEach(function(side) {
      document.getElementById("config-diff-" + side).textContent = changes.map(function(change) {
        var impact = configReloadImpact(change.path);
        return change.path.join(".") + (impact ? " [" + consoleText(impact) + "]" : "") + ":\n" + (change[side] === undefined ? "  -\n" : LiveForgeYAML.stringify(change[side]).split("\n").map(function(line) { return "  " + line; }).join("\n"));
      }).join("\n");
    });
  } catch (_) {
    summary.textContent = consoleText("Comparison unavailable");
  }
}

function refreshConfigHistory() {
  var button = document.getElementById("config-history-refresh");
  button.disabled = true;
  return apiFetch("/api/v1/server/config/history").then(function(entries) {
    var select = document.getElementById("config-history-select"), selected = select.value;
    select.replaceChildren();
    var empty = document.createElement("option");
    empty.value = ""; empty.textContent = consoleText(Array.isArray(entries) && entries.length ? "Select revision" : "No revisions");
    select.appendChild(empty);
    (Array.isArray(entries) ? entries : []).forEach(function(entry) {
      var option = document.createElement("option");
      option.value = entry.revision;
      option.textContent = formatDate(entry.created_at) + " / " + entry.revision.slice(0, 12) + " / " + formatBytes(entry.bytes);
      select.appendChild(option);
    });
    select.value = selected;
    if (!select.value) return selectConfigHistory();
  }).catch(function(err) { showManagementError("config", err); }).finally(function() { button.disabled = !canManage("viewer"); });
}

function selectConfigHistory() {
  var sequence = ++configHistorySequence;
  var revision = document.getElementById("config-history-select").value;
  configHistoryEntry = null;
  document.getElementById("config-history-document").hidden = true;
  document.querySelector('#config-compare-source option[value="history"]').disabled = true;
  updateConfigEditorControls();
  if (!revision) return Promise.resolve();
  return apiFetch("/api/v1/server/config/history/" + encodeURIComponent(revision)).then(function(entry) {
    if (sequence !== configHistorySequence) return;
    if (!entry || entry.revision !== revision || typeof entry.document !== "string") throw new Error("Comparison unavailable");
    configHistoryEntry = entry;
    var pane = document.getElementById("config-history-document");
    pane.textContent = entry.document;
    pane.hidden = false;
    document.querySelector('#config-compare-source option[value="history"]').disabled = false;
    updateConfigEditorControls();
  }).catch(function(err) { if (sequence === configHistorySequence) showManagementError("config", err); });
}

function rollbackConfigHistory() {
  if (!configHistoryEntry || !sourceWritable || !canManage("operator") || configApplyInFlight) return;
  var entry = configHistoryEntry;
  var revision = configPendingWrite ? configPendingWrite.revision : configDocumentCache && configDocumentCache.document_revision;
  if (!revision) return;
  showModal("Restore configuration revision", hasConfigDraft() ? "Discard the current draft, write the selected revision, and schedule a refresh?" : "Write the selected revision and schedule a refresh?", function() {
    if (!sourceWritable || !canManage("operator") || configApplyInFlight) return;
    var submittedRevision = configEditorRevision;
    configApplyInFlight = true;
    updateConfigEditorControls();
    return apiFetch("/api/v1/server/config/rollback", {
      method:"POST", headers:{"Content-Type":"application/json", "If-Match":'"' + revision + '"'}, body:JSON.stringify({revision:entry.revision})
    }).then(function(result) {
      configRefreshSequence++;
      configEditorBaseline = entry.document;
      configEditorBaselineRevision = result.document_revision;
      configServerDocument = entry.document;
      configPendingWrite = {document:entry.document, revision:result.document_revision, previousRevision:revision};
      if (configEditorRevision === submittedRevision) document.getElementById("config-editor").value = entry.document;
      showToast("Configuration written; refresh scheduled");
      return refreshRuntimeConfig(undefined, {forceDocument:true});
    }).then(refreshConfigHistory).catch(function(err) { showManagementError("config", err); }).finally(function() {
      configApplyInFlight = false;
      updateConfigEditorControls();
    });
  });
}

function refreshRuntimeConfigNow() {
  var button = document.getElementById("config-refresh");
  button.disabled = true;
  clearManagementError("config");
  apiFetch("/api/v1/server/config/refresh", { method: "POST" })
    .then(function() {
      showToast("Configuration refresh scheduled");
      setTimeout(refreshActiveView, 250);
    })
    .catch(function(err) { showManagementError("config", err); })
    .finally(function() {
      button.disabled = !canManage("operator");
    });
}

var configNotifyRenderKey = null;
var configNotifyTestSequence = 0;

function configNotifyFormatLabel(format) {
  switch (String(format || "").trim().toLowerCase()) {
    case "slack": return "Slack";
    case "feishu": return "Feishu";
    case "dingtalk": return "DingTalk";
    case "wecom": return "WeCom";
    case "json": case "": return "Generic JSON";
    default: return String(format);
  }
}

function configNotifyEndpointsFromDocument(doc) {
  if (!doc) return [];
  var node = doc.getIn(["notify", "http", "endpoints"]);
  if (!node) return [];
  try {
    var value = typeof node.toJSON === "function" ? node.toJSON() : node;
    return Array.isArray(value) ? value : [];
  } catch (_) {
    return [];
  }
}

function configNotifyEndpoints() {
  return configNotifyEndpointsFromDocument(configCommonDocument);
}

function configNotifyEndpointIsRedacted(ep) {
  if (!ep || typeof ep !== "object") return false;
  if (ep.secret === "[REDACTED]") return true;
  if (typeof ep.url !== "string") return false;
  return ep.url === "[REDACTED]" ||
    ep.url.indexOf("/__liveforge_redacted_path__/") >= 0 ||
    ep.url.indexOf("__liveforge_redacted__=1") >= 0 ||
    /^[a-z][a-z0-9+.-]*:\/\/REDACTED@/i.test(ep.url);
}

function updateConfigNotifyControls() {
  var canOperate = !!configCommonDocument && sourceWritable && canManage("operator");
  ["config-notify-url", "config-notify-format", "config-notify-events", "config-notify-secret", "config-notify-retry", "config-notify-timeout"].forEach(function(id) {
    var input = document.getElementById(id);
    if (input) input.disabled = !canOperate;
  });
  ["config-notify-test", "config-notify-add"].forEach(function(id) {
    var button = document.getElementById(id);
    if (button) button.disabled = !canOperate;
  });
  return canOperate;
}

function renderConfigNotifyEndpoints() {
  var tbody = document.getElementById("config-notify-tbody");
  var empty = document.getElementById("config-notify-empty");
  var state = document.getElementById("config-notify-state");
  if (!tbody || !empty || !state) return;
  var editorText = document.getElementById("config-editor").value;
  state.textContent = editorText && !configCommonDocument ? consoleText("Invalid YAML") : "";
  var canOperate = updateConfigNotifyControls();
  var endpoints = configNotifyEndpoints();
  var count = document.getElementById("config-notify-count");
  if (count) count.textContent = String(endpoints.length);
  var draft = hasConfigDraft();
  var renderKey = JSON.stringify([endpoints, canOperate, draft]);
  if (renderKey === configNotifyRenderKey) return;
  configNotifyRenderKey = renderKey;
  tbody.textContent = "";
  empty.style.display = endpoints.length ? "none" : "";
  endpoints.forEach(function(raw, index) {
    var ep = raw && typeof raw === "object" ? raw : {};
    var tr = document.createElement("tr");
    var urlCell = document.createElement("td");
    urlCell.className = "mono";
    urlCell.textContent = typeof ep.url === "string" && ep.url ? ep.url : "-";
    var formatCell = document.createElement("td");
    formatCell.textContent = consoleText(configNotifyFormatLabel(ep.format));
    var eventsCell = document.createElement("td");
    eventsCell.className = "mono";
    eventsCell.textContent = Array.isArray(ep.events) && ep.events.length ? ep.events.join(", ") : consoleText("All events");
    var retryCell = document.createElement("td");
    retryCell.textContent = typeof ep.retry === "number" || (typeof ep.retry === "string" && ep.retry) ? String(ep.retry) : "-";
    var timeoutCell = document.createElement("td");
    timeoutCell.textContent = typeof ep.timeout === "string" || typeof ep.timeout === "number" ? String(ep.timeout) : "-";
    var actionsCell = document.createElement("td");
    var redacted = configNotifyEndpointIsRedacted(ep);
    var testButton = document.createElement("button");
    testButton.type = "button";
    testButton.className = "btn";
    testButton.textContent = consoleText("Test");
    testButton.disabled = !canOperate || (redacted && draft);
    testButton.title = testButton.disabled && canOperate ? consoleText("Apply changes before testing configured endpoints") : "";
    testButton.addEventListener("click", function() { testNotifyEndpointRow(ep, index, testButton); });
    var removeButton = document.createElement("button");
    removeButton.type = "button";
    removeButton.className = "btn btn-danger";
    removeButton.textContent = consoleText("Remove");
    removeButton.disabled = !canOperate;
    removeButton.addEventListener("click", function() { removeNotifyEndpoint(index); });
    actionsCell.appendChild(testButton);
    actionsCell.appendChild(removeButton);
    tr.appendChild(urlCell);
    tr.appendChild(formatCell);
    tr.appendChild(eventsCell);
    tr.appendChild(retryCell);
    tr.appendChild(timeoutCell);
    tr.appendChild(actionsCell);
    tbody.appendChild(tr);
  });
}

function notifyEndpointFormValues() {
  return {
    url: document.getElementById("config-notify-url").value.trim(),
    format: document.getElementById("config-notify-format").value || "json",
    events: document.getElementById("config-notify-events").value.split(/[\s,]+/).filter(function(value) { return value !== ""; }),
    secret: document.getElementById("config-notify-secret").value,
    retry: document.getElementById("config-notify-retry").value.trim(),
    timeout: document.getElementById("config-notify-timeout").value.trim()
  };
}

function clearNotifyEndpointForm() {
  ["config-notify-url", "config-notify-events", "config-notify-secret", "config-notify-retry", "config-notify-timeout"].forEach(function(id) {
    document.getElementById(id).value = "";
  });
}

function updateNotifyEndpoints(mutator) {
  if (!sourceWritable || !canManage("operator")) return false;
  var editor = document.getElementById("config-editor");
  try {
    var doc = parseConfigDocument(editor.value);
    var next = mutator(configNotifyEndpointsFromDocument(doc));
    doc.setIn(["notify", "http", "endpoints"], next);
    editor.value = doc.toString();
    editor.dispatchEvent(new Event("input"));
    return true;
  } catch (_) {
    document.getElementById("config-notify-state").textContent = consoleText("Invalid YAML");
    return false;
  }
}

function notifyEndpointDurationValid(value) {
  return /^\d+(\.\d+)?(ns|us|µs|μs|ms|s|m|h)$/.test(value);
}

function addNotifyEndpoint() {
  var values = notifyEndpointFormValues();
  if (!values.url) { showToast(consoleText("Endpoint URL is required")); return; }
  if (!/^https?:\/\//i.test(values.url)) { showToast(consoleText("Endpoint URL must start with http:// or https://")); return; }
  var endpoint = { url: values.url, format: values.format };
  if (values.events.length) endpoint.events = values.events;
  if (values.secret) endpoint.secret = values.secret;
  if (values.retry) {
    if (!/^\d+$/.test(values.retry)) { showToast(consoleText("Retry must be a non-negative integer")); return; }
    endpoint.retry = Number(values.retry);
  }
  if (values.timeout) {
    if (!notifyEndpointDurationValid(values.timeout)) { showToast(consoleText("Timeout must be a duration such as 5s")); return; }
    endpoint.timeout = values.timeout;
  }
  if (!updateNotifyEndpoints(function(endpoints) { return endpoints.concat([endpoint]); })) return;
  clearNotifyEndpointForm();
  document.getElementById("config-notify-test-result").textContent = "";
  showToast(consoleText("Endpoint added to the draft"));
}

function removeNotifyEndpoint(index) {
  if (!updateNotifyEndpoints(function(endpoints) {
    return endpoints.filter(function(_, i) { return i !== index; });
  })) return;
  document.getElementById("config-notify-test-result").textContent = "";
  showToast(consoleText("Endpoint removed from the draft"));
}

function setNotifyTestStatus(text, isError) {
  var status = document.getElementById("config-notify-test-result");
  if (!status) return;
  status.textContent = text;
  status.className = isError ? "health-bad" : (text ? "health-good" : "");
}

function runNotifyTest(payload, button) {
  var sequence = ++configNotifyTestSequence;
  var original = button ? button.textContent : "";
  if (button) { button.disabled = true; button.textContent = consoleText("Testing..."); }
  setNotifyTestStatus(consoleText("Testing..."), false);
  return apiFetch("/api/v1/notify/test", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload)
  }).then(function(result) {
    if (sequence !== configNotifyTestSequence) return;
    var format = configNotifyFormatLabel(result && result.format);
    var status = result && typeof result.status === "number" && result.status ? result.status : "-";
    var latency = result && typeof result.latency_ms === "number" ? result.latency_ms : 0;
    var detail = consoleText("Webhook sent as") + " " + consoleText(format) + " · HTTP " + status + " · " + latency + " ms";
    if (result && result.delivered) {
      setNotifyTestStatus(consoleText("Test webhook delivered") + " · " + detail, false);
    } else {
      setNotifyTestStatus(consoleText("Test webhook failed") + ": " + (result && result.error ? result.error : "") + " · " + detail, true);
    }
  }).catch(function(err) {
    if (sequence !== configNotifyTestSequence) return;
    setNotifyTestStatus(consoleText("Test webhook failed") + ": " + managementErrorMessage(err), true);
  }).then(function() {
    if (button && document.body.contains(button)) {
      button.disabled = !(sourceWritable && canManage("operator"));
      button.textContent = original || consoleText("Test");
    }
  });
}

function testNotifyEndpointForm() {
  var values = notifyEndpointFormValues();
  if (!values.url) { setNotifyTestStatus(consoleText("Endpoint URL is required"), true); return; }
  var payload = { url: values.url, format: values.format };
  if (values.secret) payload.secret = values.secret;
  if (values.timeout) payload.timeout = values.timeout;
  runNotifyTest(payload, document.getElementById("config-notify-test"));
}

function testNotifyEndpointRow(ep, index, button) {
  if (configNotifyEndpointIsRedacted(ep)) {
    runNotifyTest({ index: index }, button);
    return;
  }
  var payload = { url: ep.url, format: typeof ep.format === "string" ? ep.format : "json" };
  if (typeof ep.secret === "string" && ep.secret) payload.secret = ep.secret;
  if (typeof ep.timeout === "string" && ep.timeout) payload.timeout = ep.timeout;
  runNotifyTest(payload, button);
}
