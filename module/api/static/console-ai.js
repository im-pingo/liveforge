/* === AI Operations Workspace === */
var aiTranscriptStream = "";
var aiTranscriptSequence = 0;
var aiModerationHits = Object.create(null);

function openAIWorkspace() {
  guardConsoleNavigation(function() {
    if (document.getElementById("view-ai")) {
      switchTab("ai");
      return;
    }
    location.href = "/console/ai";
  });
}

function aiStreamPath(streamKey) {
  return String(streamKey || "").trim().split("/").map(encodeURIComponent).join("/");
}

function aiSetError(err) {
  if (!err || err.name === "AbortError") return;
  var el = document.getElementById("ai-error");
  if (!el) return;
  el.textContent = managementErrorMessage(err);
  el.classList.add("show");
}

function aiEnabledLabel(enabled) {
  return consoleText(enabled ? "Enabled" : "Disabled");
}

function aiJSON(value) {
  return JSON.stringify(value == null ? {} : value, null, 2);
}

function aiFormatTranscriptTime(ms) {
  var total = Math.max(0, Number(ms) || 0) / 1000;
  var minutes = Math.floor(total / 60);
  var seconds = total - minutes * 60;
  return (minutes < 10 ? "0" : "") + minutes + ":" + (seconds < 10 ? "0" : "") + seconds.toFixed(1);
}

function aiFormatQuota(used, max) {
  var value = Number(used) || 0;
  var limit = Number(max) || 0;
  return value + " / " + (limit > 0 ? limit : "unlimited");
}

function aiFormatQuotaBytes(used, max) {
  var limit = Number(max) || 0;
  return formatBytes(used) + " / " + (limit > 0 ? formatBytes(limit) : "unlimited");
}

function aiFormatDurationMS(ms) {
  var value = Number(ms) || 0;
  return value > 0 ? (value / 1000).toFixed(1) + " s" : "-";
}

function aiHitEvidence(hit) {
  var parts = [];
  if (hit.text) parts.push(hit.text);
  if (hit.label) parts.push("label=" + hit.label);
  if (hit.event_type) parts.push("event=" + hit.event_type);
  if (hit.confidence) parts.push("confidence=" + Number(hit.confidence).toFixed(2));
  if (hit.policy) parts.push("policy=" + hit.policy);
  if (hit.kicked) parts.push("kicked");
  if (hit.applied) parts.push("applied");
  return parts.join(" | ") || "-";
}

/* --- Operations overview --- */
var aiOpsWindow = "15m";
var aiOpsEventNames = {
  on_analysis: true,
  on_moderation: true,
  on_alarm: true,
  on_alarm_enriched: true,
  on_aigc: true,
  on_capture: true,
  on_transcript: true,
  on_highlight: true
};

function aiOpsPercent(numerator, denominator, digits) {
  var bottom = Number(denominator) || 0;
  if (bottom <= 0) return "-";
  var value = (Number(numerator) || 0) / bottom * 100;
  return value.toFixed(digits == null ? 2 : digits) + "%";
}

function aiOpsSum(rows, field) {
  var total = 0;
  for (var i = 0; i < rows.length; i++) total += Number(rows[i][field]) || 0;
  return total;
}

function aiOpsEventSummary(events) {
  var cutoff = Date.now() - 3600 * 1000;
  var counts = Object.create(null);
  var total = 0;
  for (var i = 0; i < events.length; i++) {
    var item = events[i] || {};
    if (!aiOpsEventNames[item.event]) continue;
    var when = Date.parse(item.time);
    if (isNaN(when) || when < cutoff) continue;
    counts[item.event] = (counts[item.event] || 0) + 1;
    total++;
  }
  var names = Object.keys(counts).sort(function(a, b) {
    if (counts[b] !== counts[a]) return counts[b] - counts[a];
    return a < b ? -1 : a > b ? 1 : 0;
  });
  var parts = [];
  for (var j = 0; j < names.length; j++) parts.push(names[j] + " " + counts[names[j]]);
  return { total: total, mix: parts.join(", ") || "-" };
}

function aiOpsRejects(counters) {
  counters = counters || {};
  return (Number(counters.rejected_publishers) || 0) +
    (Number(counters.rejected_subscribers) || 0) +
    (Number(counters.rejected_analyze) || 0) +
    (Number(counters.rejected_voice) || 0) +
    (Number(counters.rejected_capture) || 0) +
    (Number(counters.rejected_restream) || 0);
}

function renderAIOps(streamsResponse, qoe, timeline, quota) {
  var streams = (streamsResponse && streamsResponse.streams) || [];
  var qoeStreams = (qoe && qoe.streams) || [];
  var events = (timeline && timeline.events) || [];
  var tenants = (quota && quota.tenants) || [];

  var liveStreams = 0;
  for (var i = 0; i < streams.length; i++) {
    if (streams[i] && streams[i].state === "publishing") liveStreams++;
  }
  var watchMs = aiOpsSum(qoeStreams, "watch_ms_total");
  var rebufferMs = aiOpsSum(qoeStreams, "rebuffer_ms_total");
  var sessions = aiOpsSum(qoeStreams, "sessions");
  var firstFrames = aiOpsSum(qoeStreams, "first_frames");
  var startupSamples = aiOpsSum(qoeStreams, "startup_samples");
  var startupMs = aiOpsSum(qoeStreams, "startup_ms_total");
  var eventSummary = aiOpsEventSummary(events);
  var totals = (quota && quota.totals) || {};
  var analyzeBytes = 0, voiceSeconds = 0, captureBytes = 0;
  for (var t = 0; t < tenants.length; t++) {
    var usage = (tenants[t] && tenants[t].usage) || {};
    analyzeBytes += Number(usage.analyze_bytes) || 0;
    voiceSeconds += Number(usage.voice_seconds) || 0;
    captureBytes += Number(usage.capture_bytes) || 0;
  }

  document.getElementById("ai-ops-streams").textContent = String(liveStreams);
  document.getElementById("ai-ops-viewers").textContent = String(aiOpsSum(qoeStreams, "active_sessions"));
  document.getElementById("ai-ops-unique").textContent = String(aiOpsSum(qoeStreams, "unique_viewers"));
  document.getElementById("ai-ops-rebuffer").textContent = aiOpsPercent(rebufferMs, watchMs + rebufferMs);
  document.getElementById("ai-ops-startup").textContent = startupSamples > 0 ? Math.round(startupMs / startupSamples) + " ms" : "-";
  document.getElementById("ai-ops-events").textContent = String(eventSummary.total);
  document.getElementById("ai-ops-window").textContent = "last " + aiOpsWindow;
  document.getElementById("ai-ops-first-frame").textContent = aiOpsPercent(firstFrames, sessions, 1);
  document.getElementById("ai-ops-errors").textContent = aiOpsSum(qoeStreams, "errors") + " / " + aiOpsSum(qoeStreams, "stall_count");
  document.getElementById("ai-ops-reports").textContent = String((qoe && qoe.total_reports) || 0);
  document.getElementById("ai-ops-qoe-streams").textContent = String(qoeStreams.length);
  document.getElementById("ai-ops-rejects").textContent = String(aiOpsRejects(totals));
  document.getElementById("ai-ops-usage").textContent = "analyze " + formatBytes(analyzeBytes) + " · voice " + voiceSeconds + " s · capture " + formatBytes(captureBytes);
  document.getElementById("ai-ops-event-mix").textContent = eventSummary.mix;

  var qoeTbody = document.getElementById("ai-ops-qoe-tbody");
  qoeTbody.replaceChildren();
  var qoeSorted = qoeStreams.slice().sort(function(a, b) {
    var viewers = (Number(b.active_sessions) || 0) - (Number(a.active_sessions) || 0);
    if (viewers !== 0) return viewers;
    var aKey = a.stream_key || "", bKey = b.stream_key || "";
    return aKey < bKey ? -1 : aKey > bKey ? 1 : 0;
  }).slice(0, 10);
  document.getElementById("ai-ops-qoe-empty").style.display = qoeSorted.length ? "none" : "block";
  qoeSorted.forEach(function(item) {
    var startup = (Number(item.startup_samples) || 0) > 0 && item.startup_ms_avg ? Math.round(item.startup_ms_avg) + " ms" : "-";
    var row = qoeTbody.insertRow();
    appendTextCell(row, item.stream_key || "-", "stream-key");
    appendTextCell(row, item.tenant || "-", "mono");
    appendTextCell(row, item.active_sessions || 0, "mono");
    appendTextCell(row, item.unique_viewers || 0, "mono");
    appendTextCell(row, aiOpsPercent(item.first_frames, item.sessions, 1), "mono");
    appendTextCell(row, startup, "mono");
    appendTextCell(row, aiOpsPercent(item.rebuffer_ms_total, (Number(item.watch_ms_total) || 0) + (Number(item.rebuffer_ms_total) || 0)), "mono");
    appendTextCell(row, (item.errors || 0) + " / " + (item.stall_count || 0), "mono");
  });

  var tbody = document.getElementById("ai-ops-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-ops-empty").style.display = tenants.length ? "none" : "block";
  tenants.forEach(function(tenant) {
    var usage = tenant.usage || {};
    var row = tbody.insertRow();
    appendTextCell(row, tenant.name || "-", "mono");
    appendTextCell(row, formatBytes(usage.analyze_bytes), "mono");
    appendTextCell(row, (usage.voice_seconds || 0) + " s", "mono");
    appendTextCell(row, formatBytes(usage.capture_bytes), "mono");
    appendTextCell(row, String(aiOpsRejects(tenant.counters)), "mono");
  });
}

function refreshAIOps(signal) {
  return Promise.all([
    settledRequest(apiFetch("/api/v1/streams", { signal: signal })),
    settledRequest(apiFetch("/api/v1/qoe/summary", { signal: signal, query: { window: aiOpsWindow } })),
    settledRequest(apiFetch("/api/v1/events/timeline", { signal: signal, query: { limit: 500 } })),
    settledRequest(apiFetch("/api/v1/quota/status", { signal: signal }))
  ]).then(function(results) {
    for (var i = 0; i < results.length; i++) {
      if (results[i].error && results[i].error.name !== "AbortError") return results[i].error;
    }
    renderAIOps(results[0].value || {}, results[1].value || {}, results[2].value || {}, results[3].value || {});
    return null;
  });
}

/* --- Moderation review queue --- */
function aiModerationQuery() {
  var query = { status: document.getElementById("ai-moderation-status").value, limit: 100 };
  var streamKey = document.getElementById("ai-moderation-stream").value.trim();
  if (streamKey) query.stream_key = streamKey;
  return query;
}

function refreshAIModeration(signal) {
  return Promise.all([
    settledRequest(apiFetch("/api/v1/moderation/status", { signal: signal })),
    settledRequest(apiFetch("/api/v1/moderation/reviews", { signal: signal, query: aiModerationQuery() })),
    settledRequest(apiFetch("/api/v1/captures", { signal: signal, query: { limit: 20 } }))
  ]).then(function(results) {
    var error = null;
    if (results[0].error) {
      error = results[0].error;
    } else {
      var status = results[0].value || {};
      document.getElementById("ai-mod-open").textContent = status.open || 0;
      document.getElementById("ai-mod-retained").textContent = status.retained || 0;
      document.getElementById("ai-mod-enforcement").textContent = (status.kicks || 0) + " / " + (status.mutes || 0) + " / " + (status.cuts || 0);
      document.getElementById("ai-mod-reviewed").textContent = status.reviewed || 0;
    }
    if (results[1].error) return error || results[1].error;
    var captures = results[2].error ? [] : ((results[2].value && results[2].value.captures) || []);
    renderAIModeration(results[1].value || [], captures);
    return error;
  });
}

// aiLatestSnapshots maps each stream to its newest ready snapshot so moderation
// hits show an inline thumbnail preview without a separate request.
function aiLatestSnapshots(captures) {
  var snapshots = Object.create(null);
  (captures || []).forEach(function(artifact) {
    if (artifact.kind !== "snapshot" || artifact.state !== "ready" || !artifact.id || !artifact.stream_key) return;
    if (!snapshots[artifact.stream_key]) snapshots[artifact.stream_key] = artifact;
  });
  return snapshots;
}

function renderAIModeration(hits, captures) {
  hits = hits || [];
  var snapshots = aiLatestSnapshots(captures);
  aiModerationHits = Object.create(null);
  var tbody = document.getElementById("ai-moderation-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-moderation-empty").style.display = hits.length ? "none" : "block";
  hits.forEach(function(hit) {
    aiModerationHits[hit.id] = hit;
    var row = tbody.insertRow();
    appendTextCell(row, formatDate(hit.time));
    appendTextCell(row, hit.stream_key || "-", "stream-key");
    appendTextCell(row, hit.rule || "-", "mono");
    var evidence = row.insertCell();
    evidence.className = "ai-evidence";
    var snapshot = snapshots[hit.stream_key];
    if (snapshot) {
      var previewLink = document.createElement("a");
      previewLink.className = "ai-snapshot-link";
      previewLink.href = "/api/v1/captures/" + encodeURIComponent(snapshot.id) + "/content";
      previewLink.target = "_blank";
      previewLink.rel = "noopener";
      var thumb = document.createElement("img");
      thumb.className = "ai-snapshot-thumb";
      thumb.src = previewLink.href;
      thumb.alt = consoleText("Snapshot preview");
      thumb.loading = "lazy";
      previewLink.appendChild(thumb);
      evidence.appendChild(previewLink);
    }
    var evidenceText = document.createElement("span");
    evidenceText.textContent = aiHitEvidence(hit);
    evidence.appendChild(evidenceText);
    appendTextCell(row, hit.action || "-");
    appendTextCell(row, hit.status || "-");
    var review = [hit.reviewer || "", hit.note || ""].filter(Boolean).join(": ");
    appendTextCell(row, review || "-");
    var actionCell = row.insertCell();
    var actions = document.createElement("div");
    actions.className = "ai-cell-actions";
    if (canManage("operator")) {
      if (hit.status !== "acknowledged" && hit.status !== "resolved") appendActionButton(actions, "Acknowledge", "", "ai-mod-ack", hit.id);
      if (hit.status !== "resolved") appendActionButton(actions, "Resolve", "", "ai-mod-resolve", hit.id);
      if (hit.status !== "open") appendActionButton(actions, "Reopen", "", "ai-mod-reopen", hit.id);
      if (hit.stream_key) {
        appendActionButton(actions, "Mute", "", "ai-mod-mute", hit.id);
        appendActionButton(actions, "Cut", "", "ai-mod-cut", hit.id);
        appendActionButton(actions, "Slate", "", "ai-mod-slate", hit.id);
        appendActionButton(actions, "Snapshot", "", "ai-mod-snapshot", hit.id);
        appendActionButton(actions, "Clip", "", "ai-mod-clip", hit.id);
      }
      appendActionButton(actions, "Erase", "btn-danger", "ai-mod-erase", hit.id);
    }
    actionCell.appendChild(actions);
  });
}

function aiReviewHit(hitID, status) {
  if (!canManage("operator")) return;
  var note = document.getElementById("ai-moderation-note").value.trim();
  apiFetch("/api/v1/moderation/reviews/" + encodeURIComponent(hitID), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ status: status, note: note })
  }).then(function() {
    showToast("Hit " + hitID + " marked " + status);
    return refreshAIModeration();
  }).catch(function(err) { showManagementError("ai", err); });
}

function aiCaptureSnapshot(hitID) {
  if (!canManage("operator")) return;
  var hit = aiModerationHits[hitID];
  if (!hit || !hit.stream_key) return;
  apiFetch("/api/v1/captures/snapshot/" + aiStreamPath(hit.stream_key), { method: "POST" })
    .then(function(artifact) {
      showToast("Snapshot " + ((artifact && artifact.state) || "requested") + " for " + hit.stream_key);
      return Promise.all([refreshAICaptures(), refreshAIModeration()]);
    })
    .catch(function(err) { showManagementError("ai", err); });
}

function aiCaptureClip(hitID) {
  if (!canManage("operator")) return;
  var hit = aiModerationHits[hitID];
  if (!hit || !hit.stream_key) return;
  var request = { duration_seconds: 10 };
  if (hit.window_start_ms > 0 && hit.window_end_ms > hit.window_start_ms) {
    request = { from: hit.window_start_ms, to: hit.window_end_ms };
  }
  apiFetch("/api/v1/captures/clips/" + aiStreamPath(hit.stream_key), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request)
  }).then(function(artifact) {
    showToast("Clip " + ((artifact && artifact.state) || "requested") + " for " + hit.stream_key);
    return refreshAICaptures();
  }).catch(function(err) { showManagementError("ai", err); });
}

function aiManualActionSeconds() {
  return 5;
}

function aiSendModerationAction(payload) {
  return apiFetch("/api/v1/moderation/actions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload)
  }).then(function(outcome) {
    var action = (outcome && outcome.action) || payload.action;
    var streamKey = (outcome && outcome.stream_key) || "";
    var actionLabel = consoleText(action === "mute" ? "Mute" : action === "cut" ? "Cut" : "Slate");
    showToast(consoleFormat("Moderation {action} applied to {stream}", { action: actionLabel, stream: streamKey }));
    return Promise.all([refreshAIModeration(), refreshAICaptures()]);
  }).catch(function(err) { showManagementError("ai", err); });
}

function aiModerationAction(hitID, action) {
  if (!canManage("operator")) return;
  var hit = aiModerationHits[hitID];
  if (!hit || !hit.stream_key) return;
  var seconds = aiManualActionSeconds();
  if (action === "mute" || action === "cut") {
    var title = action === "mute" ? "Mute stream" : "Cut stream";
    var template = action === "mute" ? 'Mute stream "{stream}" for {seconds} seconds?' : 'Cut stream "{stream}" for {seconds} seconds?';
    var message = consoleFormat(template, { stream: hit.stream_key, seconds: seconds });
    showModal(title, message, function() {
      return aiSendModerationAction({ hit_id: hitID, action: action, duration_ms: seconds * 1000 });
    });
    return;
  }
  if (action === "slate") {
    var slateMessage = hit.slate_stream
      ? consoleFormat('Switch stream "{stream}" to slate "{slate}"?', { stream: hit.stream_key, slate: hit.slate_stream })
      : consoleFormat('Switch stream "{stream}" to the configured slate stream?', { stream: hit.stream_key });
    showModal("Slate stream", slateMessage, function() {
      return aiSendModerationAction({ hit_id: hitID, action: "slate" });
    });
  }
}

function aiEraseHit(hitID) {
  if (!canManage("operator")) return;
  showModal("Erase moderation hit", "Permanently erase retained moderation hit " + hitID + " and its evidence?", function() {
    return apiFetch("/api/v1/moderation/reviews/" + encodeURIComponent(hitID), { method: "DELETE" })
      .then(function() { showToast("Moderation hit erased"); return refreshAIModeration(); })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

/* --- Captures --- */
function refreshAICaptures(signal) {
  return apiFetch("/api/v1/captures", { signal: signal, query: { limit: 20 } }).then(function(data) {
    renderAICaptures((data && data.captures) || []);
  });
}

function renderAICaptures(captures) {
  captures = captures || [];
  var tbody = document.getElementById("ai-captures-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-captures-empty").style.display = captures.length ? "none" : "block";
  captures.forEach(function(artifact) {
    var row = tbody.insertRow();
    appendTextCell(row, formatDate(artifact.created_at));
    appendTextCell(row, artifact.kind || "-");
    appendTextCell(row, artifact.stream_key || "-", "stream-key");
    appendTextCell(row, artifact.state || "-");
    appendTextCell(row, formatBytes(artifact.size_bytes), "mono");
    appendTextCell(row, aiFormatDurationMS(artifact.duration_ms), "mono");
    var contentCell = row.insertCell();
    if (artifact.state === "ready" && artifact.id) {
      var link = document.createElement("a");
      link.className = "btn";
      link.href = "/api/v1/captures/" + encodeURIComponent(artifact.id) + "/content";
      link.target = "_blank";
      link.rel = "noopener";
      link.textContent = consoleText(artifact.kind === "snapshot" ? "Open image" : "Open clip");
      contentCell.appendChild(link);
    } else if (artifact.error) {
      contentCell.textContent = artifact.error;
      contentCell.className = "health-bad";
    } else {
      contentCell.textContent = "-";
    }
  });
}

/* --- Transcript live view --- */
function renderAITranscriptStatus(status) {
  status = status || {};
  document.getElementById("ai-transcript-enabled").textContent = aiEnabledLabel(status.enabled);
  document.getElementById("ai-transcript-counts").textContent = (status.streams || 0) + " / " + (status.segments || 0);
  document.getElementById("ai-transcript-counters").textContent = (status.accepted || 0) + " / " + (status.dropped || 0);
  document.getElementById("ai-transcript-source").textContent = consoleText(status.from_analysis ? "Analysis events" : "API ingest");
}

function renderAITranscript(streamKey, result) {
  var segments = (result && result.segments) || [];
  var tbody = document.getElementById("ai-transcript-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-transcript-empty").style.display = segments.length ? "none" : "block";
  segments.forEach(function(segment) {
    var row = tbody.insertRow();
    appendTextCell(row, aiFormatTranscriptTime(segment.start_ms), "mono");
    appendTextCell(row, aiFormatTranscriptTime(segment.end_ms), "mono");
    appendTextCell(row, segment.speaker || "-");
    appendTextCell(row, segment.text || "");
    appendTextCell(row, segment.language || "-");
    appendTextCell(row, segment.confidence ? Number(segment.confidence).toFixed(2) : "-", "mono");
    appendTextCell(row, segment.source || "-");
  });
  var note = document.getElementById("ai-transcript-note");
  var total = Number(result && result.total) || 0;
  if (streamKey && result && result.truncated) {
    note.textContent = "Showing " + segments.length + " of " + total + " segments for " + streamKey + ".";
    note.className = "ops-capability show warn";
  } else if (streamKey && segments.length) {
    note.textContent = streamKey + ": " + total + " segment(s).";
    note.className = "ops-capability show";
  } else {
    note.textContent = "";
    note.className = "ops-capability";
  }
}

function loadAITranscript(signal, force) {
  var streamKey = aiTranscriptStream;
  var follow = document.getElementById("ai-transcript-follow").checked;
  var statusRequest = settledRequest(apiFetch("/api/v1/transcripts/status", { signal: signal }));
  if (!streamKey || (!follow && !force)) {
    if (!streamKey) renderAITranscript("", { segments: [], total: 0 });
    return statusRequest.then(function(result) {
      if (result.error) return result.error;
      renderAITranscriptStatus(result.value || {});
      return null;
    });
  }
  var sequence = ++aiTranscriptSequence;
  var transcriptRequest = settledRequest(apiFetch("/api/v1/transcripts/" + aiStreamPath(streamKey), { signal: signal, query: { limit: 100 } }));
  return Promise.all([statusRequest, transcriptRequest]).then(function(results) {
    var error = results[0].error || null;
    if (!results[0].error) renderAITranscriptStatus(results[0].value || {});
    if (results[1].error) return error || results[1].error;
    if (sequence !== aiTranscriptSequence) return error;
    renderAITranscript(streamKey, results[1].value || {});
    return error;
  });
}

/* --- Analysis sessions --- */
function renderAIAnalyzeBackends(backends) {
  var list = document.getElementById("ai-analyze-backends");
  list.replaceChildren();
  (backends || []).forEach(function(name) {
    var option = document.createElement("option");
    option.value = name;
    list.appendChild(option);
  });
}

function renderAIAnalyzeSessions(sessions) {
  sessions = sessions || [];
  var tbody = document.getElementById("ai-analyze-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-analyze-empty").style.display = sessions.length ? "none" : "block";
  sessions.forEach(function(session) {
    var row = tbody.insertRow();
    appendTextCell(row, session.id, "mono");
    appendTextCell(row, session.stream_key || "-", "stream-key");
    appendTextCell(row, session.backend || "-");
    appendTextCell(row, session.trigger || (session.manual ? "manual" : "-"));
    appendTextCell(row, session.mode || "-");
    var stateCell = appendTextCell(row, session.state || "-");
    if (session.last_error) stateCell.title = session.last_error;
    appendTextCell(row, (session.windows_sent || 0) + " / " + (session.windows_dropped || 0) + " / " + (session.windows_skipped || 0), "mono");
    appendTextCell(row, session.events_received || 0, "mono");
    appendTextCell(row, formatDate(session.started_at));
    appendTextCell(row, session.expires_at ? formatDate(session.expires_at) : "-");
    var actionCell = row.insertCell();
    var actions = document.createElement("div");
    actions.className = "ai-cell-actions";
    if (canManage("operator") && session.state && session.state !== "stopped" && session.state !== "completed" && session.state !== "expired") {
      appendActionButton(actions, "Stop", "btn-danger", "ai-analyze-stop", session.id);
    }
    actionCell.appendChild(actions);
  });
}

function refreshAIAnalyze(signal) {
  return Promise.all([
    settledRequest(apiFetch("/api/v1/analyze/status", { signal: signal })),
    settledRequest(apiFetch("/api/v1/analyze/sessions", { signal: signal }))
  ]).then(function(results) {
    var error = null;
    if (results[0].error) {
      error = results[0].error;
    } else {
      var status = results[0].value || {};
      document.getElementById("ai-analyze-active").textContent = status.active_sessions || 0;
      document.getElementById("ai-analyze-jobs").textContent = (status.jobs_sent || 0) + " / " + (status.jobs_failed || 0);
      document.getElementById("ai-analyze-events").textContent = status.events_emitted || 0;
      document.getElementById("ai-analyze-skips").textContent = (status.consent_skips || 0) + " / " + (status.quota_rejects || 0);
      renderAIAnalyzeBackends(status.backends || []);
    }
    if (results[1].error) return error || results[1].error;
    renderAIAnalyzeSessions((results[1].value && results[1].value.sessions) || []);
    return error;
  });
}

function startAIAnalyzeSession(event) {
  if (event) event.preventDefault();
  if (!canManage("operator")) return;
  var streamKey = document.getElementById("ai-analyze-stream").value.trim();
  if (!streamKey) { showToast("Enter a stream key"); return; }
  var request = { stream_key: streamKey };
  var backend = document.getElementById("ai-analyze-backend").value.trim();
  if (backend) request.backend = backend;
  var mode = document.getElementById("ai-analyze-mode").value;
  if (mode === "video") { request.video = true; request.audio = false; }
  if (mode === "audio") { request.video = false; request.audio = true; }
  if (mode === "both") { request.video = true; request.audio = true; }
  var duration = Number(document.getElementById("ai-analyze-duration").value);
  if (duration > 0) request.duration_ms = Math.round(duration * 1000);
  apiFetch("/api/v1/analyze/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request)
  }).then(function(data) {
    var session = data && data.session;
    showToast("Analysis session " + ((session && session.id) || "started"));
    return refreshAIAnalyze();
  }).catch(function(err) { showManagementError("ai", err); });
}

function stopAIAnalyzeSession(sessionID) {
  if (!canManage("operator")) return;
  showModal("Stop analysis session", "Stop analysis session " + sessionID + "?", function() {
    return apiFetch("/api/v1/analyze/sessions/" + encodeURIComponent(sessionID), { method: "DELETE" })
      .then(function() { showToast("Analysis session stopped"); return refreshAIAnalyze(); })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

/* --- Voice AI calls --- */
function renderAIVoiceCalls(calls) {
  calls = calls || [];
  var tbody = document.getElementById("ai-voice-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-voice-empty").style.display = calls.length ? "none" : "block";
  calls.forEach(function(call) {
    var row = tbody.insertRow();
    appendTextCell(row, call.stream_key || "-", "stream-key");
    appendTextCell(row, call.call_id || "-", "mono");
    appendTextCell(row, call.direction || "-");
    appendTextCell(row, call.state || "-");
    appendTextCell(row, formatDate(call.started_at));
    appendTextCell(row, call.reconnects || 0, "mono");
    appendTextCell(row, call.frames_sent || 0, "mono");
    var actionCell = row.insertCell();
    var actions = document.createElement("div");
    actions.className = "ai-cell-actions";
    if (canManage("operator") && call.call_id) appendActionButton(actions, "Hang up", "btn-danger", "ai-voice-hangup", call.call_id);
    actionCell.appendChild(actions);
  });
}

function refreshAIVoice(signal) {
  return Promise.all([
    settledRequest(apiFetch("/api/v1/voiceai/status", { signal: signal })),
    settledRequest(apiFetch("/api/v1/voiceai/calls", { signal: signal }))
  ]).then(function(results) {
    var error = null;
    if (results[0].error) {
      error = results[0].error;
    } else {
      var status = results[0].value || {};
      document.getElementById("ai-voice-active").textContent = status.active_calls || 0;
      document.getElementById("ai-voice-frames").textContent = status.frames_sent || 0;
      document.getElementById("ai-voice-bargeins").textContent = (status.barge_ins || 0) + " / " + (status.clears || 0);
      document.getElementById("ai-voice-reconnects").textContent = status.reconnects || 0;
      document.getElementById("ai-voice-enabled").textContent = aiEnabledLabel(status.enabled);
      document.getElementById("ai-voice-endpoint").textContent = status.endpoint || "-";
      document.getElementById("ai-voice-protocol").textContent = (status.protocol || "-") + " / " + (status.sample_rate ? status.sample_rate + " Hz" : "-");
      document.getElementById("ai-voice-outbound").textContent = aiEnabledLabel(status.outbound_enabled);
    }
    if (results[1].error) return error || results[1].error;
    renderAIVoiceCalls((results[1].value && results[1].value.calls) || []);
    return error;
  });
}

function dialAIVoiceCall(event) {
  if (event) event.preventDefault();
  if (!canManage("operator")) return;
  var target = document.getElementById("ai-voice-target").value.trim();
  var streamKey = document.getElementById("ai-voice-stream").value.trim();
  if (!target || !streamKey) { showToast("Enter a dial target and stream key"); return; }
  apiFetch("/api/v1/voiceai/calls", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ target: target, stream_key: streamKey })
  }).then(function(data) {
    showToast("Outbound call " + ((data && data.call_id) || "started") + " -> " + ((data && data.stream_key) || streamKey));
    return refreshAIVoice();
  }).catch(function(err) { showManagementError("ai", err); });
}

function hangupAIVoiceCall(callID) {
  if (!canManage("operator")) return;
  showModal("Hang up voice call", "Stop voice bridge " + callID + " and hang up its call?", function() {
    return apiFetch("/api/v1/voiceai/calls/" + encodeURIComponent(callID), { method: "DELETE" })
      .then(function() { showToast("Voice call hung up"); return refreshAIVoice(); })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

/* --- Tenant quotas --- */
function renderAIQuota(snapshot) {
  snapshot = snapshot || {};
  document.getElementById("ai-quota-enabled").textContent = aiEnabledLabel(snapshot.enabled);
  document.getElementById("ai-quota-window").textContent = snapshot.window || "-";
  var totals = snapshot.totals || {};
  document.getElementById("ai-quota-rejected").textContent = (totals.rejected_publishers || 0) + " / " + (totals.rejected_subscribers || 0) + " / " + (totals.rejected_analyze || 0);
  document.getElementById("ai-quota-rejected-cost").textContent = (totals.rejected_voice || 0) + " / " + (totals.rejected_capture || 0);
  var tenants = snapshot.tenants || [];
  var tbody = document.getElementById("ai-quota-tbody");
  var persist = snapshot.persist;
  var persistField = document.getElementById("ai-quota-persist");
  if (!persist || !persist.enabled) {
    persistField.textContent = consoleText("Disabled");
    persistField.className = "ops-field-value";
    persistField.title = "";
  } else {
    persistField.textContent = consoleText(persist.healthy ? "Healthy" : "Unhealthy") + (persist.last_saved_at ? " · " + formatDate(persist.last_saved_at) : "");
    persistField.className = "ops-field-value " + (persist.healthy ? "health-good" : "health-bad");
    persistField.title = persist.last_error || "";
  }
  var tbody = document.getElementById("ai-quota-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-quota-empty").style.display = tenants.length ? "none" : "block";
  tenants.forEach(function(tenant) {
    var limits = tenant.limits || {};
    var usage = tenant.usage || {};
    var counters = tenant.counters || {};
    var row = tbody.insertRow();
    appendTextCell(row, tenant.name || "-", "mono");
    appendTextCell(row, tenant.stream_pattern || "-", "mono");
    appendTextCell(row, aiFormatQuota(usage.publishers, limits.max_publishers), "mono");
    appendTextCell(row, aiFormatQuota(usage.subscribers, limits.max_subscribers), "mono");
    appendTextCell(row, aiFormatQuota(usage.analyze_sessions, limits.max_analyze_sessions), "mono");
    appendTextCell(row, aiFormatQuota(usage.voice_calls, limits.max_voice_calls), "mono");
    appendTextCell(row, aiFormatQuotaBytes(usage.capture_bytes, limits.max_capture_bytes), "mono");
    appendTextCell(row, formatBytes(usage.analyze_bytes), "mono");
    appendTextCell(row, (usage.voice_seconds || 0) + " s", "mono");
    appendTextCell(row, (counters.admitted_publishers || 0) + "+" + (counters.admitted_subscribers || 0) + " / " +
      (counters.rejected_publishers || 0) + "+" + (counters.rejected_subscribers || 0) + "+" + (counters.rejected_analyze || 0) + "+" +
      (counters.rejected_voice || 0) + "+" + (counters.rejected_capture || 0), "mono");
  });
}

function refreshAIQuota(signal) {
  return apiFetch("/api/v1/quota/status", { signal: signal }).then(function(snapshot) {
    renderAIQuota(snapshot || {});
  });
}

/* --- Privacy consent --- */
function renderAIPrivacyRecord(record) {
  document.getElementById("ai-privacy-record").textContent = aiJSON(record || {});
}

function renderAIPrivacyRecords(records, emptyText) {
  records = records || [];
  var tbody = document.getElementById("ai-privacy-tbody");
  tbody.replaceChildren();
  var empty = document.getElementById("ai-privacy-empty");
  empty.style.display = records.length ? "none" : "block";
  var sub = empty.querySelector(".empty-sub");
  if (sub) sub.textContent = consoleText(emptyText || "No stored consent records");
  records.forEach(function(record) {
    var row = tbody.insertRow();
    appendTextCell(row, record.stream_key || "-", "stream-key");
    appendTextCell(row, record.status || "-");
    appendTextCell(row, (record.purposes || []).join(", ") || "-");
    appendTextCell(row, formatDate(record.updated_at));
    appendTextCell(row, record.updated_by || "-");
    appendTextCell(row, record.note || "-");
    var actionCell = row.insertCell();
    var actions = document.createElement("div");
    actions.className = "ai-cell-actions";
    if (canManage("operator")) {
      appendActionButton(actions, "Withdraw", "", "ai-privacy-withdraw", record.stream_key);
      appendActionButton(actions, "Erase", "btn-danger", "ai-privacy-erase", record.stream_key);
    }
    actionCell.appendChild(actions);
  });
}

function refreshAIPrivacy(signal) {
  var requests = [settledRequest(apiFetch("/api/v1/privacy/status", { signal: signal }))];
  if (canManage("operator")) requests.push(settledRequest(apiFetch("/api/v1/privacy/consent", { signal: signal })));
  return Promise.all(requests).then(function(results) {
    var error = null;
    if (results[0].error) {
      error = results[0].error;
    } else {
      var status = results[0].value || {};
      document.getElementById("ai-privacy-count").textContent = status.consent_records || 0;
      document.getElementById("ai-privacy-default").textContent = status.consent_default || "-";
      document.getElementById("ai-privacy-redaction").textContent = aiEnabledLabel(status.redaction_enabled);
      document.getElementById("ai-privacy-patterns").textContent = (status.patterns || []).length + (status.custom_patterns ? " + " + status.custom_patterns + " custom" : "");
    }
    if (results.length < 2) {
      renderAIPrivacyRecords([], "Operator role required to list consent decisions");
      return error;
    }
    if (results[1].error) return error || results[1].error;
    renderAIPrivacyRecords((results[1].value && results[1].value.records) || []);
    return error;
  });
}

function loadAIPrivacyConsent(event) {
  if (event) event.preventDefault();
  var streamKey = document.getElementById("ai-privacy-stream").value.trim();
  if (!streamKey) { showToast("Enter a stream key"); return; }
  apiFetch("/api/v1/privacy/consent/" + aiStreamPath(streamKey))
    .then(function(record) {
      record = record || {};
      renderAIPrivacyRecord(record);
      document.getElementById("ai-privacy-status").value = record.status === "denied" ? "denied" : "granted";
      document.getElementById("ai-privacy-purposes").value = (record.purposes || []).join(",");
      document.getElementById("ai-privacy-note").value = record.note || "";
    })
    .catch(function(err) { showManagementError("ai", err); });
}

function saveAIPrivacyConsent() {
  if (!canManage("operator")) return;
  var streamKey = document.getElementById("ai-privacy-stream").value.trim();
  if (!streamKey) { showToast("Enter a stream key"); return; }
  var purposes = document.getElementById("ai-privacy-purposes").value.split(",").map(function(value) { return value.trim(); }).filter(Boolean);
  var request = {
    status: document.getElementById("ai-privacy-status").value,
    note: document.getElementById("ai-privacy-note").value.trim()
  };
  if (purposes.length) request.purposes = purposes;
  apiFetch("/api/v1/privacy/consent/" + aiStreamPath(streamKey), {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request)
  }).then(function(record) {
    renderAIPrivacyRecord(record || {});
    showToast("Consent saved for " + streamKey);
    return refreshAIPrivacy();
  }).catch(function(err) { showManagementError("ai", err); });
}

function withdrawAIPrivacyConsent(streamKey) {
  if (!canManage("operator")) return;
  showModal("Withdraw consent", 'Withdraw AI processing consent for "' + streamKey + '"?', function() {
    return apiFetch("/api/v1/privacy/consent/" + aiStreamPath(streamKey), { method: "DELETE" })
      .then(function() { showToast("Consent withdrawn for " + streamKey); return refreshAIPrivacy(); })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

function eraseAIPrivacyConsent(streamKey) {
  if (!canManage("operator")) return;
  showModal("Erase consent record", 'Permanently erase the stored consent record for "' + streamKey + '"?', function() {
    return apiFetch("/api/v1/privacy/consent/" + aiStreamPath(streamKey), { method: "DELETE", query: { erase: "true" } })
      .then(function() { showToast("Consent record erased"); return refreshAIPrivacy(); })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

function eraseAllAIPrivacyConsent() {
  if (!canManage("operator")) return;
  showModal("Erase all consent records", "Permanently erase every stored consent decision?", function() {
    return apiFetch("/api/v1/privacy/consent", { method: "DELETE", query: { confirm: "erase_all" } })
      .then(function(data) {
        showToast("Erased " + ((data && data.erased) || 0) + " consent record(s)");
        return refreshAIPrivacy();
      })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

/* --- Automatic highlights --- */
function aiHighlightWindow(item) {
  if (!item.window_start_ms && !item.window_end_ms) return "-";
  return aiFormatTranscriptTime(item.window_start_ms || 0) + " - " + aiFormatTranscriptTime(item.window_end_ms || 0);
}

function renderAIHighlightsStatus(status) {
  status = status || {};
  document.getElementById("ai-highlights-enabled").textContent = aiEnabledLabel(status.enabled);
  document.getElementById("ai-highlights-events").textContent = (status.events && status.events.length) ? status.events.join(", ") : consoleText("all");
  document.getElementById("ai-highlights-rewind").textContent = consoleText(status.rewind ? "DVR rewind with live fallback" : "Live clip");
  document.getElementById("ai-highlights-pattern").textContent = status.stream_pattern || "-";
  document.getElementById("ai-highlights-triggered").textContent = status.triggered || 0;
  document.getElementById("ai-highlights-ready").textContent = (status.ready || 0) + " / " + (status.failed || 0);
  document.getElementById("ai-highlights-queue").textContent = (status.queue_depth || 0) + " / " + (status.active_jobs || 0);
  document.getElementById("ai-highlights-skipped").textContent = (status.skipped || 0) + " / " + (status.dropped || 0);
  var note = document.getElementById("ai-highlights-note");
  if (status.last_error) {
    note.textContent = status.last_error;
    note.className = "ops-capability show warn";
  } else {
    note.textContent = "";
    note.className = "ops-capability";
  }
}

function renderAIHighlights(highlights) {
  highlights = highlights || [];
  var tbody = document.getElementById("ai-highlights-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-highlights-empty").style.display = highlights.length ? "none" : "block";
  highlights.forEach(function(item) {
    var row = tbody.insertRow();
    appendTextCell(row, formatDate(item.created_at));
    appendTextCell(row, item.stream_key || "-", "stream-key");
    appendTextCell(row, item.trigger || "-");
    var eventText = item.event_type || "-";
    if (item.label && item.label !== item.event_type) eventText += " / " + item.label;
    appendTextCell(row, eventText);
    appendTextCell(row, item.text || "-");
    appendTextCell(row, aiHighlightWindow(item), "mono");
    var stateText = item.state || "-";
    if (item.truncated) stateText += " (" + consoleText("Truncated") + ")";
    appendTextCell(row, stateText);
    var clipCell = row.insertCell();
    if (item.state === "ready" && item.capture_id) {
      var link = document.createElement("a");
      link.className = "btn";
      link.href = "/api/v1/captures/" + encodeURIComponent(item.capture_id) + "/content";
      link.target = "_blank";
      link.rel = "noopener";
      link.textContent = consoleText("Open clip");
      clipCell.appendChild(link);
    } else if (item.error) {
      clipCell.textContent = item.error;
      clipCell.className = "health-bad";
    } else {
      clipCell.textContent = "-";
    }
  });
}

function refreshAIHighlights(signal) {
  var streamKey = (document.getElementById("ai-highlights-stream").value || "").trim();
  var state = document.getElementById("ai-highlights-state").value || "";
  var statusRequest = settledRequest(apiFetch("/api/v1/highlights/status", { signal: signal }));
  var listRequest = settledRequest(apiFetch("/api/v1/highlights", { signal: signal, query: { limit: 20, stream_key: streamKey, state: state } }));
  return Promise.all([statusRequest, listRequest]).then(function(results) {
    if (!results[0].error) renderAIHighlightsStatus(results[0].value || {});
    if (results[1].error) return results[1].error;
    renderAIHighlights((results[1].value && results[1].value.highlights) || []);
    return results[0].error || null;
  });
}

/* --- Transcript search --- */
var aiTranscriptSearchSequence = 0;

function renderAITranscriptSearch(query, result) {
  var results = (result && result.results) || [];
  var tbody = document.getElementById("ai-transcript-search-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-transcript-search-empty").style.display = results.length ? "none" : "block";
  results.forEach(function(segment) {
    var row = tbody.insertRow();
    appendTextCell(row, segment.stream_key || "-", "stream-key");
    appendTextCell(row, aiFormatTranscriptTime(segment.start_ms), "mono");
    appendTextCell(row, aiFormatTranscriptTime(segment.end_ms), "mono");
    appendTextCell(row, segment.speaker || "-");
    appendTextCell(row, segment.text || "");
    appendTextCell(row, segment.language || "-");
  });
  var note = document.getElementById("ai-transcript-search-note");
  if (query && result && result.total) {
    note.textContent = result.truncated
      ? consoleFormat("Showing {shown} of {total} matches for {query}.", { shown: results.length, total: result.total, query: query })
      : consoleFormat("{total} match(es) for {query}.", { total: result.total, query: query });
    note.className = "ops-capability show";
  } else if (query) {
    note.textContent = consoleFormat("No matches for {query}.", { query: query });
    note.className = "ops-capability show";
  } else {
    note.textContent = "";
    note.className = "ops-capability";
  }
}

function searchAITranscripts(event) {
  if (event) event.preventDefault();
  var query = (document.getElementById("ai-transcript-search-q").value || "").trim();
  var sequence = ++aiTranscriptSearchSequence;
  if (!query) {
    renderAITranscriptSearch("", { results: [], total: 0 });
    return Promise.resolve(null);
  }
  return settledRequest(apiFetch("/api/v1/transcripts/search", { query: { q: query, limit: 50 } })).then(function(result) {
    if (sequence !== aiTranscriptSearchSequence) return null;
    if (result.error) return result.error;
    renderAITranscriptSearch(query, result.value || {});
    return null;
  });
}

/* --- Viewer chat --- */
function renderAIChatStatus(status) {
  status = status || {};
  document.getElementById("ai-chat-enabled").textContent = aiEnabledLabel(status.enabled);
  document.getElementById("ai-chat-access").textContent = status.access || "-";
  document.getElementById("ai-chat-moderation").textContent = aiEnabledLabel(status.moderation);
  document.getElementById("ai-chat-pattern").textContent = status.stream_pattern || "-";
  document.getElementById("ai-chat-rooms").textContent = (status.rooms || 0) + " / " + (status.clients || 0);
  document.getElementById("ai-chat-accepted").textContent = (status.accepted || 0) + " / " + (status.rejected || 0);
  document.getElementById("ai-chat-filtered").textContent = (status.blocked || 0) + " / " + (status.redacted || 0);
  document.getElementById("ai-chat-bot").textContent = (status.bot_messages || 0) + " / " + (status.deleted || 0);
  var note = document.getElementById("ai-chat-note");
  if (status.last_error) {
    note.textContent = status.last_error;
    note.className = "ops-capability show warn";
  } else {
    note.textContent = "";
    note.className = "ops-capability";
  }
}

function renderAIChatRoom(view) {
  view = view || {};
  document.getElementById("ai-chat-room-viewers").textContent = view.viewers || 0;
  document.getElementById("ai-chat-room-likes").textContent = view.likes || 0;
  var product = view.product;
  document.getElementById("ai-chat-room-product").textContent = product
    ? (product.title || "-") + (product.price ? " (" + product.price + ")" : "")
    : "-";
  var messages = view.messages || [];
  var tbody = document.getElementById("ai-chat-tbody");
  tbody.replaceChildren();
  document.getElementById("ai-chat-empty").style.display = messages.length ? "none" : "block";
  messages.forEach(function(message) {
    var row = tbody.insertRow();
    appendTextCell(row, formatDate(message.created_at));
    appendTextCell(row, message.kind || "-");
    appendTextCell(row, message.name || "-");
    appendTextCell(row, message.text || "");
    var actionCell = row.insertCell();
    var actions = document.createElement("div");
    actions.className = "ai-cell-actions";
    if (canManage("operator") && message.id) appendActionButton(actions, "Delete", "btn-danger", "ai-chat-delete", message.id);
    actionCell.appendChild(actions);
  });
}

function refreshAIChat(signal) {
  var streamKey = (document.getElementById("ai-chat-stream").value || "").trim();
  var statusRequest = settledRequest(apiFetch("/api/v1/chat/status", { signal: signal }));
  var roomRequest = streamKey
    ? settledRequest(apiFetch("/api/v1/chat/streams/" + aiStreamPath(streamKey), { signal: signal, query: { limit: 100 } }))
    : Promise.resolve({ value: null });
  return Promise.all([statusRequest, roomRequest]).then(function(results) {
    if (!results[0].error) renderAIChatStatus(results[0].value || {});
    if (results[1].error) return results[1].error;
    if (results[1].value) renderAIChatRoom(results[1].value);
    return results[0].error || null;
  });
}

function postAIChatMessage(event) {
  if (event) event.preventDefault();
  if (!canManage("operator")) return;
  var streamKey = (document.getElementById("ai-chat-stream").value || "").trim();
  if (!streamKey) { showToast("Enter a stream key"); return; }
  var text = (document.getElementById("ai-chat-post-text").value || "").trim();
  if (!text) { showToast("Enter a message"); return; }
  var request = {
    kind: document.getElementById("ai-chat-post-kind").value,
    text: text
  };
  var name = (document.getElementById("ai-chat-post-name").value || "").trim();
  if (name) request.name = name;
  apiFetch("/api/v1/chat/streams/" + aiStreamPath(streamKey), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request)
  }).then(function() {
    document.getElementById("ai-chat-post-text").value = "";
    showToast("Chat message posted");
    return refreshAIChat();
  }).catch(function(err) { showManagementError("ai", err); });
}

function deleteAIChatMessage(messageID) {
  if (!canManage("operator")) return;
  showModal("Delete chat message", "Delete chat message " + messageID + "?", function() {
    return apiFetch("/api/v1/chat/messages/" + encodeURIComponent(messageID), { method: "DELETE" })
      .then(function() { showToast("Chat message deleted"); return refreshAIChat(); })
      .catch(function(err) { showManagementError("ai", err); });
  });
}

function pinAIChatProduct(event) {
  if (event) event.preventDefault();
  if (!canManage("operator")) return;
  var streamKey = (document.getElementById("ai-chat-stream").value || "").trim();
  if (!streamKey) { showToast("Enter a stream key"); return; }
  var product = {
    title: (document.getElementById("ai-chat-product-title").value || "").trim(),
    price: (document.getElementById("ai-chat-product-price").value || "").trim(),
    url: (document.getElementById("ai-chat-product-url").value || "").trim(),
    image_url: (document.getElementById("ai-chat-product-image").value || "").trim()
  };
  if (!product.title) { showToast("Enter a product title"); return; }
  apiFetch("/api/v1/chat/products/" + aiStreamPath(streamKey), {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(product)
  }).then(function() {
    showToast("Product card pinned");
    return refreshAIChat();
  }).catch(function(err) { showManagementError("ai", err); });
}

function unpinAIChatProduct() {
  if (!canManage("operator")) return;
  var streamKey = (document.getElementById("ai-chat-stream").value || "").trim();
  if (!streamKey) { showToast("Enter a stream key"); return; }
  apiFetch("/api/v1/chat/products/" + aiStreamPath(streamKey), { method: "DELETE" })
    .then(function() { showToast("Product card unpinned"); return refreshAIChat(); })
    .catch(function(err) { showManagementError("ai", err); });
}

/* --- Workspace refresh and polling --- */
function registerAIActionHandlers() {
  dynamicActionHandlers["ai-mod-ack"] = function(value) { aiReviewHit(value, "acknowledged"); };
  dynamicActionHandlers["ai-mod-resolve"] = function(value) { aiReviewHit(value, "resolved"); };
  dynamicActionHandlers["ai-mod-reopen"] = function(value) { aiReviewHit(value, "open"); };
  dynamicActionHandlers["ai-mod-snapshot"] = function(value) { aiCaptureSnapshot(value); };
  dynamicActionHandlers["ai-mod-clip"] = function(value) { aiCaptureClip(value); };
  dynamicActionHandlers["ai-mod-mute"] = function(value) { aiModerationAction(value, "mute"); };
  dynamicActionHandlers["ai-mod-cut"] = function(value) { aiModerationAction(value, "cut"); };
  dynamicActionHandlers["ai-mod-slate"] = function(value) { aiModerationAction(value, "slate"); };
  dynamicActionHandlers["ai-mod-erase"] = function(value) { aiEraseHit(value); };
  dynamicActionHandlers["ai-analyze-stop"] = function(value) { stopAIAnalyzeSession(value); };
  dynamicActionHandlers["ai-voice-hangup"] = function(value) { hangupAIVoiceCall(value); };
  dynamicActionHandlers["ai-privacy-withdraw"] = function(value) { withdrawAIPrivacyConsent(value); };
  dynamicActionHandlers["ai-privacy-erase"] = function(value) { eraseAIPrivacyConsent(value); };
  dynamicActionHandlers["ai-chat-delete"] = function(value) { deleteAIChatMessage(value); };
}

function refreshAIWorkspace(signal) {
  clearManagementError("ai");
  return settledRequest(apiFetch("/api/v1/security/status", { signal: signal })).then(function(result) {
    if (result.error) return result.error;
    var status = result.value || {};
    if (status.console_role) managementRole = status.console_role;
    applyManagementPermissions();
    return Promise.all([
      refreshAIOps(signal),
      refreshAIModeration(signal),
      refreshAICaptures(signal),
      refreshAIHighlights(signal),
      loadAITranscript(signal, false),
      refreshAIAnalyze(signal),
      refreshAIVoice(signal),
      refreshAIQuota(signal),
      refreshAIPrivacy(signal),
      refreshAIChat(signal)
    ]).then(function(errors) {
      for (var i = 0; i < errors.length; i++) {
        if (errors[i] && errors[i].name !== "AbortError") return errors[i];
      }
      return null;
    });
  }).then(function(error) {
    if (error) aiSetError(error);
  }).catch(function(err) {
    if (err && err.name === "AbortError") return;
    aiSetError(err);
  });
}

function initializeConsoleAI() {
  document.getElementById("ai-refresh").addEventListener("click", function() { refreshAIWorkspace(); });
  document.getElementById("ai-moderation-filter").addEventListener("submit", function(event) {
    event.preventDefault();
    refreshAIModeration().then(function(error) { if (error) showManagementError("ai", error); });
  });
  document.getElementById("ai-transcript-form").addEventListener("submit", function(event) {
    event.preventDefault();
    aiTranscriptStream = document.getElementById("ai-transcript-stream").value.trim();
    aiTranscriptSequence++;
    loadAITranscript(undefined, true).then(function(error) { if (error) showManagementError("ai", error); });
  });
  document.getElementById("ai-highlights-filter").addEventListener("submit", function(event) {
    event.preventDefault();
    refreshAIHighlights().then(function(error) { if (error) showManagementError("ai", error); });
  });
  document.getElementById("ai-transcript-search-form").addEventListener("submit", function(event) {
    searchAITranscripts(event).then(function(error) { if (error) showManagementError("ai", error); });
  });
  document.getElementById("ai-analyze-form").addEventListener("submit", startAIAnalyzeSession);
  document.getElementById("ai-voice-dial-form").addEventListener("submit", dialAIVoiceCall);
  document.getElementById("ai-privacy-form").addEventListener("submit", loadAIPrivacyConsent);
  document.getElementById("ai-privacy-save").addEventListener("click", saveAIPrivacyConsent);
  document.getElementById("ai-privacy-erase-all").addEventListener("click", eraseAllAIPrivacyConsent);
  document.getElementById("ai-chat-room-form").addEventListener("submit", function(event) {
    event.preventDefault();
    refreshAIChat().then(function(error) { if (error) showManagementError("ai", error); });
  });
  document.getElementById("ai-chat-post-form").addEventListener("submit", postAIChatMessage);
  document.getElementById("ai-chat-product-form").addEventListener("submit", pinAIChatProduct);
  document.getElementById("ai-chat-product-unpin").addEventListener("click", unpinAIChatProduct);
}

registerAIActionHandlers();
