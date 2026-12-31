/*! LiveForge Player 1.0.0 - official watch and embed player for LiveForge streams.
 * Fallback order: WHEP (WebRTC) -> LL-HLS/HLS -> HTTP-FLV.
 * Supports viewer tokens, WebVTT subtitle and dub audio switching, simulcast
 * layer selection, an explicit AIGC label overlay, and QoE beacon reports.
 */
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory();
  } else {
    root.LiveForgePlayer = factory();
  }
})(typeof globalThis !== "undefined" ? globalThis : this, function () {
  "use strict";

  var VERSION = "1.0.0";
  var DEFAULT_PROTOCOLS = ["webrtc", "hls", "flv"];
  var PROTOCOL_LABELS = { webrtc: "WebRTC", hls: "HLS", flv: "FLV" };
  var AIGC_SESSION_PREFIX = "com.liveforge.aigc.";
  var AIGC_DATERANGE_CLASS = "com.liveforge.aigc";
  var AIGC_DEFAULT_LABEL = "AIGC";
  var ATTEMPT_TIMEOUT_MS = 15000;
  var SAMPLE_INTERVAL_MS = 10000;

  var STYLE_TEXT = [
    ".lf-player{position:relative;width:100%;height:100%;min-height:160px;background:#000;color:#e6edf3;overflow:hidden;font-family:-apple-system,BlinkMacSystemFont,\"Segoe UI\",Roboto,\"Helvetica Neue\",Arial,sans-serif;border-radius:inherit}",
    ".lf-player video.lf-video{position:absolute;inset:0;width:100%;height:100%;object-fit:contain;background:#000}",
    ".lf-player .lf-aigc{position:absolute;top:12px;left:12px;z-index:3;display:flex;flex-wrap:wrap;align-items:center;gap:6px;max-width:calc(100% - 24px);padding:4px 10px;border-radius:12px;background:rgba(0,0,0,.74);border:1px solid rgba(255,255,255,.4);color:#fff;font-size:12px;font-weight:600;line-height:1.4;pointer-events:auto;cursor:default}",
    ".lf-player .lf-aigc[hidden]{display:none}",
    ".lf-player .lf-aigc-dot{flex:none;width:8px;height:8px;border-radius:50%;background:#f0b429}",
    ".lf-player .lf-aigc-text{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}",
    ".lf-player .lf-aigc-disclosure{flex-basis:100%;font-weight:400;font-size:11px;line-height:1.35;white-space:normal}",
    ".lf-player .lf-aigc-disclosure[hidden]{display:none}",
    ".lf-player .lf-status{position:absolute;inset:0;z-index:2;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:12px;padding:16px;text-align:center;background:rgba(0,0,0,.6);color:#e6edf3;font-size:14px;line-height:1.5}",
    ".lf-player .lf-status[hidden]{display:none}",
    ".lf-player .lf-status.lf-error{color:#ffb4ab}",
    ".lf-player .lf-retry{display:none;padding:6px 14px;border-radius:6px;border:1px solid #58a6ff;background:transparent;color:#58a6ff;font-size:13px;cursor:pointer}",
    ".lf-player .lf-retry[hidden]{display:none}",
    ".lf-player .lf-controls{position:absolute;left:0;right:0;bottom:0;z-index:4;display:flex;align-items:center;gap:8px;padding:10px 12px;background:linear-gradient(transparent,rgba(0,0,0,.8));opacity:0;transition:opacity .2s}",
    ".lf-player:hover .lf-controls,.lf-player:focus-within .lf-controls{opacity:1}",
    ".lf-player .lf-btn{flex:none;padding:4px 10px;border-radius:6px;border:1px solid rgba(255,255,255,.28);background:rgba(0,0,0,.4);color:#e6edf3;font-size:12px;cursor:pointer}",
    ".lf-player .lf-select{padding:4px 6px;border-radius:6px;border:1px solid rgba(255,255,255,.28);background:rgba(0,0,0,.6);color:#e6edf3;font-size:12px;max-width:160px}",
    ".lf-player .lf-select[hidden]{display:none}",
    ".lf-player .lf-spacer{flex:1 1 auto}",
    ".lf-player .lf-protocol{flex:none;font-size:11px;letter-spacing:.06em;text-transform:uppercase;color:#9aa4af}",
    ".lf-player .lf-protocol[hidden]{display:none}"
  ].join("\n");

  function nowMs() {
    if (typeof performance !== "undefined" && performance && typeof performance.now === "function") {
      return performance.now();
    }
    return Date.now();
  }

  function trimSlash(value) {
    return String(value || "").replace(/\/+$/, "");
  }

  function streamKeyPath(streamKey) {
    return String(streamKey || "").split("/").map(function (segment) {
      return encodeURIComponent(segment);
    }).join("/");
  }

  function appendQuery(url, key, value) {
    var separator = url.indexOf("?") >= 0 ? "&" : "?";
    return url + separator + key + "=" + encodeURIComponent(value);
  }

  function withToken(url, token) {
    if (!token) return url;
    if (url.indexOf("token=") >= 0) return url;
    return appendQuery(url, "token", token);
  }

  function parseAttrList(input) {
    var attrs = {};
    var s = String(input || "");
    var i = 0;
    while (i < s.length) {
      while (i < s.length && (s.charAt(i) === "," || s.charAt(i) === " " || s.charAt(i) === "\t")) i++;
      var keyStart = i;
      while (i < s.length && s.charAt(i) !== "=" && s.charAt(i) !== ",") i++;
      var key = s.slice(keyStart, i).trim();
      if (s.charAt(i) !== "=") {
        if (i < s.length) i++;
        continue;
      }
      i++;
      var value = "";
      if (s.charAt(i) === '"') {
        i++;
        var buf = "";
        while (i < s.length && s.charAt(i) !== '"') {
          if (s.charAt(i) === "\\" && i + 1 < s.length) i++;
          buf += s.charAt(i);
          i++;
        }
        if (s.charAt(i) === '"') i++;
        value = buf;
      } else {
        var valueStart = i;
        while (i < s.length && s.charAt(i) !== ",") i++;
        value = s.slice(valueStart, i).trim();
      }
      if (key) attrs[key.toUpperCase()] = value;
    }
    return attrs;
  }

  // parseAIGCMetadata extracts the LiveForge AIGC label carried in an HLS
  // master playlist (EXT-X-SESSION-DATA and EXT-X-DATERANGE).
  function parseAIGCMetadata(playlistText) {
    var meta = null;
    var fields = { "label": "label", "source": "source", "format": "format", "generator": "generator", "provider": "provider", "content-id": "contentId", "template": "template", "disclosure": "disclosure" };
    var lines = String(playlistText || "").split(/\r?\n/);
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i].trim();
      if (line.indexOf("#EXT-X-SESSION-DATA:") === 0) {
        var attrs = parseAttrList(line.slice("#EXT-X-SESSION-DATA:".length));
        var dataID = attrs["DATA-ID"] || "";
        if (dataID.indexOf(AIGC_SESSION_PREFIX) === 0) {
          var field = fields[dataID.slice(AIGC_SESSION_PREFIX.length).toLowerCase()];
          if (field && attrs.VALUE) {
            if (!meta) meta = {};
            if (!meta[field]) meta[field] = attrs.VALUE;
          }
        }
      } else if (line.indexOf("#EXT-X-DATERANGE:") === 0) {
        var range = parseAttrList(line.slice("#EXT-X-DATERANGE:".length));
        if ((range.CLASS || "") === AIGC_DATERANGE_CLASS) {
          if (!meta) meta = {};
          if (!meta.label && range["X-LIVEFORGE-AIGC-LABEL"]) meta.label = range["X-LIVEFORGE-AIGC-LABEL"];
          if (!meta.source && range["X-LIVEFORGE-AIGC-SOURCE"]) meta.source = range["X-LIVEFORGE-AIGC-SOURCE"];
          if (!meta.format && range["X-LIVEFORGE-AIGC-FORMAT"]) meta.format = range["X-LIVEFORGE-AIGC-FORMAT"];
          if (!meta.generator && range["X-LIVEFORGE-AIGC-GENERATOR"]) meta.generator = range["X-LIVEFORGE-AIGC-GENERATOR"];
          if (!meta.provider && range["X-LIVEFORGE-AIGC-PROVIDER"]) meta.provider = range["X-LIVEFORGE-AIGC-PROVIDER"];
          if (!meta.contentId && range["X-LIVEFORGE-AIGC-CONTENT-ID"]) meta.contentId = range["X-LIVEFORGE-AIGC-CONTENT-ID"];
          if (!meta.template && range["X-LIVEFORGE-AIGC-TEMPLATE"]) meta.template = range["X-LIVEFORGE-AIGC-TEMPLATE"];
          if (!meta.disclosure && range["X-LIVEFORGE-AIGC-DISCLOSURE"]) meta.disclosure = range["X-LIVEFORGE-AIGC-DISCLOSURE"];
        }
      }
    }
    if (meta) {
      if (!meta.label) meta.label = AIGC_DEFAULT_LABEL;
      if (!meta.format) meta.format = "";
      if (!meta.template) meta.template = "";
      if (!meta.disclosure) meta.disclosure = "";
    }
    return meta;
  }

  // aigcFromState converts the server AIGCState shape embedded in watch pages.
  function aigcFromState(state) {
    if (!state) return null;
    var declared = state.declared || null;
    var inbound = state.inbound || null;
    var source = declared || inbound;
    if (!source && !state.implicit) return null;
    source = source || {};
    if (!source.label && !source.generator && !source.provider && !source.content_id &&
        !source.template && !source.disclosure && !state.implicit) return null;
    var format = "";
    if (declared) format = state.format || "";
    else if (inbound) format = state.inbound_format || "";
    return {
      label: source.label || AIGC_DEFAULT_LABEL,
      generator: source.generator || "",
      provider: source.provider || "",
      contentId: source.content_id || "",
      template: source.template || "",
      disclosure: source.disclosure || "",
      format: format,
      source: declared ? "declared" : (inbound ? "inbound" : "implicit")
    };
  }

  function resolveAuthority(listen, hostname) {
    var value = String(listen == null ? "" : listen).trim();
    if (!value) return "";
    if (value.charAt(0) === ":") return hostname + value;
    if (value.charAt(0) === "[") {
      var close = value.indexOf("]");
      if (close > 0) {
        var host = value.slice(1, close);
        var suffix = value.slice(close + 1);
        if (host === "::" || host === "0:0:0:0:0:0:0:0" || host === "0.0.0.0" || host === "*") {
          return hostname + suffix;
        }
        return value;
      }
    }
    var separator = value.lastIndexOf(":");
    if (separator > 0) {
      var rawHost = value.slice(0, separator);
      if (rawHost === "0.0.0.0" || rawHost === "::" || rawHost === "*") {
        return hostname + value.slice(separator);
      }
    }
    return value;
  }

  function buildBase(scheme, listen, hostname) {
    var authority = resolveAuthority(listen, hostname);
    if (!authority) return "";
    if (/^[a-z][a-z0-9+.-]*:\/\//i.test(authority)) return trimSlash(authority);
    var cleanScheme = scheme === "https" ? "https" : "http";
    return cleanScheme + "//" + authority;
  }

  function isInsecureBase(base, pageProtocol) {
    return pageProtocol === "https:" && /^http:\/\//i.test(base || "");
  }

  function randomSessionID() {
    try {
      if (typeof crypto !== "undefined" && crypto.getRandomValues) {
        var bytes = new Uint8Array(12);
        crypto.getRandomValues(bytes);
        var hex = "";
        for (var i = 0; i < bytes.length; i++) hex += ("0" + bytes[i].toString(16)).slice(-2);
        return "lf-" + hex;
      }
    } catch (ignore) {}
    return "lf-" + Math.random().toString(36).slice(2) + Date.now().toString(36);
  }

  function waitForIce(pc) {
    return new Promise(function (resolve) {
      if (pc.iceGatheringState === "complete") {
        resolve();
        return;
      }
      var resolved = false;
      function done() {
        if (resolved) return;
        resolved = true;
        resolve();
      }
      pc.onicecandidate = function (event) {
        if (!event || event.candidate === null || event.candidate.type === "host") done();
      };
      pc.onicegatheringstatechange = function () {
        if (pc.iceGatheringState === "complete") done();
      };
      setTimeout(done, 500);
    });
  }

  function resolveURL(location, base) {
    if (!location) return "";
    try {
      return new URL(location, base).toString();
    } catch (ignore) {
      return location;
    }
  }

  function ensureStyle() {
    if (typeof document === "undefined") return;
    if (document.getElementById("lf-player-style")) return;
    var style = document.createElement("style");
    style.id = "lf-player-style";
    style.textContent = STYLE_TEXT;
    (document.head || document.documentElement).appendChild(style);
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  function makeButton(className, text, label) {
    var button = el("button", className, text);
    button.type = "button";
    if (label) button.setAttribute("aria-label", label);
    return button;
  }

  function makeSelect(className, label) {
    var select = el("select", className);
    select.setAttribute("aria-label", label);
    select.hidden = true;
    return select;
  }

  function trackLabel(track, index) {
    var name = track && (track.name || track.label || track.lang);
    var lang = track && track.lang;
    if (!name) return "Track " + (index + 1);
    if (lang && name !== lang) return name + " (" + lang + ")";
    return name;
  }

  function Player(root, options) {
    options = options || {};
    if (!root) throw new Error("LiveForgePlayer.create requires a container element");
    this.root = root;
    this.options = options;
    this.streamKey = String(options.streamKey || "").trim();
    if (!this.streamKey) throw new Error("LiveForgePlayer: streamKey is required");
    this.mode = options.mode === "embed" ? "embed" : "watch";
    this.token = options.token ? String(options.token) : "";
    this.authRequired = !!options.authRequired;
    this.qoeEnabled = options.qoe !== false;
    this.qoeEndpoint = options.qoeEndpoint || "/api/v1/qoe";
    this.sessionID = randomSessionID();
    this.layers = Array.isArray(options.simulcastLayers) ? options.simulcastLayers.slice() : [];
    this.selectedLayer = options.layer ? String(options.layer) : "auto";
    this.forcedProtocol = options.protocol ? String(options.protocol).toLowerCase() : "";
    this.protocolOrder = Array.isArray(options.protocols) && options.protocols.length ? options.protocols : DEFAULT_PROTOCOLS;
    this.autoPlay = options.autoPlay !== false;
    this.muted = options.muted !== false;
    this.destroyed = false;
    this.cleaning = false;
    this.state = "idle";
    this.attemptId = 0;
    this.attemptProtocol = "";
    this.currentProtocol = "";
    this.candidates = [];
    this.attemptIndex = -1;
    this.hls = null;
    this.mpegtsPlayer = null;
    this.pc = null;
    this.whepSessionURL = "";
    this.nativeTrackHandler = null;
    this.subtitleTracks = [];
    this.audioTracks = [];
    this.subtitleIndex = -1;
    this.audioIndex = 0;
    this.sessionStartedAt = 0;
    this.firstFrameRecorded = false;
    this.endedSent = false;
    this.watchedMs = 0;
    this.playingSince = null;
    this.stallStart = null;
    this.connectTimer = null;
    this.sampleTimer = null;
    this.lastAttemptError = "";

    this.computeBases();
    this.buildDom();
    this.bindMediaEvents();
    this.renderControls();

    var initialAIGC = aigcFromState(options.aigc);
    if (initialAIGC) this.showAIGCLabel(initialAIGC);

    if (this.authRequired && !this.token) {
      this.showFatal("A viewer token is required for this stream. Add ?token=... to the page URL.", false);
      return;
    }
    if (this.autoPlay) this.start();
  }

  Player.prototype.computeBases = function () {
    var loc = (typeof window !== "undefined" && window.location) || { hostname: "localhost", protocol: "http:", host: "localhost" };
    var endpoints = this.options.endpoints || {};
    var schemes = this.options.endpointSchemes || {};
    var pageScheme = loc.protocol === "https:" ? "https" : "http";
    var httpScheme = schemes.http === "https" || schemes.http === "http" ? schemes.http : pageScheme;
    var webrtcScheme = schemes.webrtc === "https" || schemes.webrtc === "http" ? schemes.webrtc : pageScheme;
    var hasEndpoints = !!(endpoints.http || endpoints.webrtc);

    if (this.options.httpBase) {
      this.httpBase = trimSlash(this.options.httpBase);
    } else if (endpoints.http) {
      this.httpBase = buildBase(httpScheme, endpoints.http, loc.hostname);
    } else if (hasEndpoints) {
      this.httpBase = "";
    } else {
      this.httpBase = trimSlash(loc.protocol + "//" + loc.host);
    }

    if (this.options.webrtcBase) {
      this.webrtcBase = trimSlash(this.options.webrtcBase);
    } else if (endpoints.webrtc) {
      this.webrtcBase = buildBase(webrtcScheme, endpoints.webrtc, loc.hostname);
    } else {
      this.webrtcBase = "";
    }
    this.pageProtocol = loc.protocol;
  };

  Player.prototype.insecureBase = function (base) {
    return isInsecureBase(base, this.pageProtocol);
  };

  Player.prototype.nativeHlsSupported = function () {
    if (typeof document === "undefined") return false;
    var probe = document.createElement("video");
    return !!(probe.canPlayType && probe.canPlayType("application/vnd.apple.mpegurl"));
  };

  Player.prototype.supportsProtocol = function (protocol) {
    if (protocol === "webrtc") {
      var hasRTC = (typeof window !== "undefined" && typeof window.RTCPeerConnection !== "undefined") || typeof RTCPeerConnection !== "undefined";
      return hasRTC && !!this.webrtcBase && !this.insecureBase(this.webrtcBase);
    }
    if (protocol === "hls") {
      if (!this.httpBase || this.insecureBase(this.httpBase)) return false;
      if (typeof Hls !== "undefined" && typeof Hls.isSupported === "function" && Hls.isSupported()) return true;
      return this.nativeHlsSupported();
    }
    if (protocol === "flv") {
      if (!this.httpBase || this.insecureBase(this.httpBase)) return false;
      return typeof mpegts !== "undefined" && typeof mpegts.isSupported === "function" && mpegts.isSupported();
    }
    return false;
  };

  Player.prototype.protocolCandidates = function () {
    var order = this.forcedProtocol ? [this.forcedProtocol] : this.protocolOrder;
    var out = [];
    for (var i = 0; i < order.length; i++) {
      var name = String(order[i] || "").toLowerCase();
      if (name === "ll-hls" || name === "hls.js") name = "hls";
      if (name === "whep") name = "webrtc";
      if (out.indexOf(name) >= 0) continue;
      if (this.supportsProtocol(name)) out.push(name);
    }
    return out;
  };

  Player.prototype.buildDom = function () {
    var root = this.root;
    ensureStyle();
    root.textContent = "";
    if (root.classList) {
      root.classList.add("lf-player");
      root.classList.add("lf-mode-" + this.mode);
    }

    var video = el("video", "lf-video");
    video.setAttribute("playsinline", "");
    video.setAttribute("webkit-playsinline", "");
    video.playsInline = true;
    video.autoplay = this.autoPlay;
    video.muted = this.muted;
    video.controls = false;
    video.preload = "auto";
    root.appendChild(video);
    this.video = video;

    var aigc = el("div", "lf-aigc");
    aigc.hidden = true;
    aigc.appendChild(el("span", "lf-aigc-dot"));
    var aigcText = el("span", "lf-aigc-text");
    aigc.appendChild(aigcText);
    var aigcDisclosure = el("span", "lf-aigc-disclosure");
    aigcDisclosure.hidden = true;
    aigc.appendChild(aigcDisclosure);
    root.appendChild(aigc);
    this.aigcEl = aigc;
    this.aigcTextEl = aigcText;
    this.aigcDisclosureEl = aigcDisclosure;

    var status = el("div", "lf-status");
    var statusText = el("span", "lf-status-text");
    var retry = makeButton("lf-retry", "Retry", "Retry playback");
    retry.hidden = true;
    status.appendChild(statusText);
    status.appendChild(retry);
    root.appendChild(status);
    status.hidden = true;
    this.statusEl = status;
    this.statusTextEl = statusText;
    this.retryEl = retry;

    var controls = el("div", "lf-controls");
    var playBtn = makeButton("lf-btn lf-play", "Play", "Play or pause");
    var muteBtn = makeButton("lf-btn lf-mute", "Unmute", "Mute or unmute");
    var layerSelect = makeSelect("lf-select lf-layer", "Playback layer");
    var subtitleSelect = makeSelect("lf-select lf-subtitles", "Subtitles");
    var audioSelect = makeSelect("lf-select lf-audio", "Audio track");
    var protocolBadge = el("span", "lf-protocol");
    protocolBadge.hidden = true;
    controls.appendChild(playBtn);
    controls.appendChild(muteBtn);
    controls.appendChild(layerSelect);
    controls.appendChild(subtitleSelect);
    controls.appendChild(audioSelect);
    controls.appendChild(el("span", "lf-spacer"));
    controls.appendChild(protocolBadge);
    root.appendChild(controls);

    this.controls = controls;
    this.playBtn = playBtn;
    this.muteBtn = muteBtn;
    this.layerSelect = layerSelect;
    this.subtitleSelect = subtitleSelect;
    this.audioSelect = audioSelect;
    this.protocolBadge = protocolBadge;

    var self = this;
    playBtn.addEventListener("click", function () { self.onPlayButton(); });
    muteBtn.addEventListener("click", function () { self.onMuteButton(); });
    layerSelect.addEventListener("change", function () { self.onLayerChange(); });
    subtitleSelect.addEventListener("change", function () { self.applySubtitle(subtitleSelect.value); });
    audioSelect.addEventListener("change", function () { self.applyAudio(audioSelect.value); });
    retry.addEventListener("click", function () { self.retry(); });
  };

  Player.prototype.onPlayButton = function () {
    if (this.destroyed) return;
    if (this.state === "error") {
      this.retry();
      return;
    }
    var video = this.video;
    if (video.paused) {
      var self = this;
      var promise = null;
      try { promise = video.play(); } catch (ignore) {}
      if (promise && typeof promise.catch === "function") {
        promise.catch(function (err) {
          if (self.destroyed) return;
          self.setStatus("Play failed: " + ((err && err.message) || err), true, true);
        });
      }
    } else {
      video.pause();
    }
  };

  Player.prototype.onMuteButton = function () {
    if (!this.video) return;
    this.video.muted = !this.video.muted;
    this.updateMuteButton();
  };

  Player.prototype.onLayerChange = function () {
    var value = this.layerSelect.value || "auto";
    this.selectedLayer = value;
    if (this.currentProtocol === "webrtc" && (this.state === "connecting" || this.state === "playing")) {
      this.beginAttempt("webrtc");
    }
  };

  Player.prototype.updatePlayButton = function () {
    if (!this.playBtn || !this.video) return;
    var playing = this.state === "playing" && !this.video.paused;
    this.playBtn.textContent = playing ? "Pause" : "Play";
  };

  Player.prototype.updateMuteButton = function () {
    if (!this.muteBtn || !this.video) return;
    this.muteBtn.textContent = this.video.muted ? "Unmute" : "Mute";
  };

  Player.prototype.setSelectOptions = function (select, options, selected) {
    var key = JSON.stringify(options) + "|" + selected;
    if (select.getAttribute("data-key") === key) return;
    select.setAttribute("data-key", key);
    select.textContent = "";
    for (var i = 0; i < options.length; i++) {
      var option = document.createElement("option");
      option.value = options[i].value;
      option.textContent = options[i].label;
      select.appendChild(option);
    }
    select.value = selected;
  };

  Player.prototype.renderControls = function () {
    if (!this.controls) return;
    var label = PROTOCOL_LABELS[this.currentProtocol] || this.currentProtocol;
    this.protocolBadge.textContent = label || "";
    this.protocolBadge.hidden = !label;

    var showLayer = this.currentProtocol === "webrtc" && this.layers.length > 0;
    this.layerSelect.hidden = !showLayer;
    if (showLayer) {
      var layerOptions = [{ value: "auto", label: "Auto" }];
      var hasSelected = false;
      for (var i = 0; i < this.layers.length; i++) {
        layerOptions.push({ value: this.layers[i], label: this.layers[i] });
        if (this.layers[i] === this.selectedLayer) hasSelected = true;
      }
      if (!hasSelected && this.selectedLayer !== "auto") {
        layerOptions.push({ value: this.selectedLayer, label: this.selectedLayer });
      }
      this.setSelectOptions(this.layerSelect, layerOptions, this.selectedLayer || "auto");
    }

    var showSubtitles = this.subtitleTracks.length > 0;
    this.subtitleSelect.hidden = !showSubtitles;
    if (showSubtitles) {
      var subtitleOptions = [{ value: "-1", label: "Subtitles off" }];
      for (var s = 0; s < this.subtitleTracks.length; s++) {
        subtitleOptions.push({ value: String(s), label: trackLabel(this.subtitleTracks[s], s) });
      }
      this.setSelectOptions(this.subtitleSelect, subtitleOptions, String(this.subtitleIndex));
    }

    var showAudio = this.audioTracks.length > 0;
    this.audioSelect.hidden = !showAudio;
    if (showAudio) {
      var audioOptions = [];
      for (var a = 0; a < this.audioTracks.length; a++) {
        audioOptions.push({ value: String(a), label: trackLabel(this.audioTracks[a], a) });
      }
      this.setSelectOptions(this.audioSelect, audioOptions, String(this.audioIndex));
    }

    this.updatePlayButton();
    this.updateMuteButton();
  };

  Player.prototype.applySubtitle = function (value) {
    var index = parseInt(value, 10);
    if (isNaN(index)) index = -1;
    this.subtitleIndex = index;
    if (this.hls) {
      try {
        this.hls.subtitleDisplay = index >= 0;
        this.hls.subtitleTrack = index;
      } catch (ignore) {}
      return;
    }
    var tracks = this.video && this.video.textTracks;
    if (!tracks) return;
    var visible = 0;
    for (var i = 0; i < tracks.length; i++) {
      var track = tracks[i];
      if (track.kind !== "subtitles" && track.kind !== "captions") continue;
      track.mode = (index >= 0 && visible === index) ? "showing" : "disabled";
      visible++;
    }
  };

  Player.prototype.applyAudio = function (value) {
    var index = parseInt(value, 10);
    if (isNaN(index) || index < 0) index = 0;
    this.audioIndex = index;
    if (this.hls && typeof this.hls.audioTrack !== "undefined") {
      try {
        if (index < (this.hls.audioTracks || []).length) this.hls.audioTrack = index;
      } catch (ignore) {}
      return;
    }
    var tracks = this.video && this.video.audioTracks;
    if (!tracks) return;
    for (var i = 0; i < tracks.length; i++) {
      if ("enabled" in tracks[i]) tracks[i].enabled = i === index;
    }
  };

  Player.prototype.syncNativeTracks = function () {
    var self = this;
    var video = this.video;
    if (!video) return;
    var subtitles = [];
    var textTracks = video.textTracks;
    if (textTracks) {
      for (var i = 0; i < textTracks.length; i++) {
        var track = textTracks[i];
        if (track.kind === "subtitles" || track.kind === "captions") {
          subtitles.push({ name: track.label || track.language, lang: track.language });
        }
      }
    }
    var audios = [];
    if (video.audioTracks) {
      for (var j = 0; j < video.audioTracks.length; j++) {
        var audioTrack = video.audioTracks[j];
        audios.push({ name: audioTrack.label || audioTrack.language, lang: audioTrack.language });
      }
    }
    self.subtitleTracks = subtitles;
    self.audioTracks = audios;
    self.renderControls();
  };

  Player.prototype.bindMediaEvents = function () {
    var self = this;
    var video = this.video;
    this.onPlaying = function () { self.handlePlaying(); };
    this.onWaiting = function () { self.handleWaiting(); };
    this.onPause = function () { self.handlePause(); };
    this.onPlay = function () { self.updatePlayButton(); };
    this.onError = function () { self.handleMediaError(); };
    video.addEventListener("playing", this.onPlaying);
    video.addEventListener("waiting", this.onWaiting);
    video.addEventListener("pause", this.onPause);
    video.addEventListener("play", this.onPlay);
    video.addEventListener("error", this.onError);
    this.onPageHide = function () { self.sendEnded(); };
    if (typeof window !== "undefined" && window.addEventListener) {
      window.addEventListener("pagehide", this.onPageHide);
    }
  };

  Player.prototype.handlePlaying = function () {
    if (this.cleaning || this.destroyed) return;
    var now = nowMs();
    if (this.state === "connecting") {
      this.clearConnectTimer();
      this.state = "playing";
      this.hideStatus();
      this.playingSince = now;
      this.stallStart = null;
      if (!this.firstFrameRecorded) {
        this.firstFrameRecorded = true;
        var startup = Math.max(0, Math.round(now - this.sessionStartedAt));
        this.sendQoE("first_frame", { startup_ms: startup });
        this.startSampleTimer();
      }
      this.updatePlayButton();
      return;
    }
    if (this.state === "playing") {
      this.hideStatus();
      if (this.stallStart !== null) {
        var rebuffer = Math.max(0, Math.round(now - this.stallStart));
        this.stallStart = null;
        this.playingSince = now;
        if (rebuffer > 0) this.sendQoE("rebuffer", { rebuffer_ms: rebuffer, stall_count: 1 });
      } else if (this.playingSince === null) {
        this.playingSince = now;
      }
      this.updatePlayButton();
    }
  };

  Player.prototype.handleWaiting = function () {
    if (this.cleaning || this.destroyed) return;
    if (this.state !== "playing") return;
    if (this.playingSince !== null) {
      this.watchedMs += Math.max(0, nowMs() - this.playingSince);
      this.playingSince = null;
    }
    if (this.stallStart === null) this.stallStart = nowMs();
    this.setStatus("Buffering...", false, false);
  };

  Player.prototype.handlePause = function () {
    if (this.cleaning || this.destroyed) return;
    if (this.playingSince !== null) {
      this.watchedMs += Math.max(0, nowMs() - this.playingSince);
      this.playingSince = null;
    }
    this.updatePlayButton();
  };

  Player.prototype.handleMediaError = function () {
    if (this.cleaning || this.destroyed) return;
    if (this.state !== "connecting" && this.state !== "playing") return;
    var error = this.video && this.video.error;
    var code = error && error.code ? " (code " + error.code + ")" : "";
    this.failAttempt(this.attemptId, "Media error" + code);
  };

  Player.prototype.setStatus = function (message, isError, showRetry) {
    if (!this.statusEl) return;
    if (!message) {
      this.hideStatus();
      return;
    }
    this.statusTextEl.textContent = message;
    this.statusEl.hidden = false;
    this.statusEl.className = "lf-status" + (isError ? " lf-error" : "");
    this.retryEl.hidden = !showRetry;
  };

  Player.prototype.hideStatus = function () {
    if (!this.statusEl) return;
    this.statusEl.hidden = true;
    this.statusTextEl.textContent = "";
  };

  Player.prototype.showAIGCLabel = function (meta) {
    if (!meta || !this.aigcEl) return;
    var detail = [];
    if (meta.provider) detail.push(meta.provider);
    if (meta.generator) detail.push(meta.generator);
    if (meta.contentId) detail.push("ID " + meta.contentId);
    this.aigcTextEl.textContent = meta.label || AIGC_DEFAULT_LABEL;
    if (this.aigcDisclosureEl) {
      var disclosure = meta.disclosure || "";
      this.aigcDisclosureEl.textContent = disclosure;
      this.aigcDisclosureEl.hidden = !disclosure;
    }
    this.aigcEl.title = "AI-generated content" + (detail.length ? ": " + detail.join(" · ") : "");
    this.aigcEl.hidden = false;
  };

  Player.prototype.clearConnectTimer = function () {
    if (this.connectTimer) {
      clearTimeout(this.connectTimer);
      this.connectTimer = null;
    }
  };

  Player.prototype.startSampleTimer = function () {
    var self = this;
    if (this.sampleTimer) return;
    this.sampleTimer = setInterval(function () { self.sendSample(); }, SAMPLE_INTERVAL_MS);
  };

  Player.prototype.currentWatchedMs = function () {
    var total = this.watchedMs;
    if (this.playingSince !== null) total += Math.max(0, nowMs() - this.playingSince);
    return Math.max(0, Math.round(total));
  };

  Player.prototype.currentResolution = function () {
    var video = this.video;
    if (!video || !video.videoWidth || !video.videoHeight) return "";
    return video.videoWidth + "x" + video.videoHeight;
  };

  Player.prototype.currentLatencyMs = function () {
    if (this.currentProtocol === "hls" && this.hls) {
      if (typeof this.hls.latency === "number" && isFinite(this.hls.latency) && this.hls.latency >= 0) {
        return Math.round(this.hls.latency * 1000);
      }
      if (typeof this.hls.liveSyncPosition === "number" && isFinite(this.hls.liveSyncPosition) && this.video && isFinite(this.video.currentTime)) {
        var delta = this.hls.liveSyncPosition - this.video.currentTime;
        if (delta > 0) return Math.round(delta * 1000);
      }
    }
    return 0;
  };

  Player.prototype.collectWebRTCLatency = function (callback) {
    var pc = this.pc;
    if (!pc || typeof pc.getStats !== "function") {
      callback(0);
      return;
    }
    var done = false;
    function finish(value) {
      if (done) return;
      done = true;
      callback(value);
    }
    try {
      pc.getStats().then(function (report) {
        var ms = 0;
        report.forEach(function (stat) {
          if (stat.type === "inbound-rtp" && (stat.kind === "video" || stat.kind === "audio") && stat.jitterBufferEmittedCount > 0) {
            var value = (stat.jitterBufferDelay / stat.jitterBufferEmittedCount) * 1000;
            if (value > ms) ms = value;
          }
        });
        finish(ms);
      }).catch(function () { finish(0); });
    } catch (ignore) {
      finish(0);
    }
    setTimeout(function () { finish(0); }, 1000);
  };

  Player.prototype.sendSample = function () {
    var self = this;
    if (!this.firstFrameRecorded) return;
    var payload = { watched_ms: this.currentWatchedMs(), resolution: this.currentResolution() };
    if (this.currentProtocol === "webrtc" && this.pc) {
      this.collectWebRTCLatency(function (ms) {
        if (ms > 0) payload.latency_ms = Math.round(ms);
        self.sendQoE("sample", payload);
      });
      return;
    }
    var latency = this.currentLatencyMs();
    if (latency > 0) payload.latency_ms = latency;
    this.sendQoE("sample", payload);
  };

  Player.prototype.sendQoE = function (event, extra) {
    if (!this.qoeEnabled || !this.qoeEndpoint) return;
    var payload = {
      stream_key: this.streamKey,
      session_id: this.sessionID,
      protocol: this.currentProtocol || "unknown",
      event: event
    };
    if (extra) {
      for (var key in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, key)) payload[key] = extra[key];
      }
    }
    var body = JSON.stringify(payload);
    try {
      if (typeof navigator !== "undefined" && typeof navigator.sendBeacon === "function" && typeof Blob !== "undefined") {
        var blob = new Blob([body], { type: "application/json" });
        if (navigator.sendBeacon(this.qoeEndpoint, blob)) return;
      }
    } catch (ignore) {}
    try {
      if (typeof fetch === "function") {
        fetch(this.qoeEndpoint, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: body,
          keepalive: true
        }).catch(function () {});
      }
    } catch (ignore) {}
  };

  Player.prototype.sendEnded = function () {
    if (!this.qoeEnabled || this.endedSent || !this.sessionStartedAt) return;
    this.endedSent = true;
    var payload = { watched_ms: this.currentWatchedMs(), resolution: this.currentResolution() };
    var latency = this.currentLatencyMs();
    if (latency > 0) payload.latency_ms = latency;
    this.sendQoE("ended", payload);
  };

  Player.prototype.start = function () {
    if (this.destroyed) return;
    if (this.authRequired && !this.token) {
      this.showFatal("A viewer token is required for this stream. Add ?token=... to the page URL.", false);
      return;
    }
    this.candidates = this.protocolCandidates();
    if (!this.candidates.length) {
      var message = this.forcedProtocol
        ? "Playback protocol \"" + this.forcedProtocol + "\" is not available in this browser."
        : "No supported playback protocol is available in this browser.";
      this.showFatal(message, false);
      return;
    }
    if (!this.sessionStartedAt) {
      this.sessionStartedAt = nowMs();
      this.sendQoE("start");
    }
    this.attemptIndex = -1;
    this.tryNextProtocol();
  };

  Player.prototype.tryNextProtocol = function () {
    if (this.destroyed) return;
    this.attemptIndex++;
    if (this.attemptIndex >= this.candidates.length) {
      var message = this.lastAttemptError || "Stream is unavailable.";
      this.showFatal("Unable to play stream. " + message, true);
      this.sendQoE("error", { error: message });
      return;
    }
    this.beginAttempt(this.candidates[this.attemptIndex]);
  };

  Player.prototype.beginAttempt = function (protocol) {
    if (this.destroyed) return;
    this.cleanupAttempt();
    this.attemptId++;
    var gen = this.attemptId;
    var self = this;
    this.attemptProtocol = protocol;
    this.currentProtocol = protocol;
    this.state = "connecting";
    this.setStatus("Connecting via " + (PROTOCOL_LABELS[protocol] || protocol) + "...", false, false);
    this.renderControls();
    if (!this.sessionStartedAt) {
      this.sessionStartedAt = nowMs();
      this.sendQoE("start");
    }
    this.clearConnectTimer();
    this.connectTimer = setTimeout(function () {
      if (gen !== self.attemptId || self.destroyed) return;
      self.lastAttemptError = (PROTOCOL_LABELS[protocol] || protocol) + " did not start in time";
      self.failAttempt(gen, self.lastAttemptError);
    }, ATTEMPT_TIMEOUT_MS);
    try {
      if (protocol === "webrtc") this.startWebRTC(gen);
      else if (protocol === "hls") this.startHLS(gen);
      else if (protocol === "flv") this.startFLV(gen);
      else this.failAttempt(gen, "Unknown protocol: " + protocol);
    } catch (err) {
      this.failAttempt(gen, (err && err.message) || String(err));
    }
  };

  Player.prototype.failAttempt = function (gen, message) {
    if (gen !== this.attemptId || this.destroyed) return;
    this.lastAttemptError = message || "playback failed";
    this.clearConnectTimer();
    this.cleanupAttempt();
    this.attemptId++;
    this.tryNextProtocol();
  };

  Player.prototype.showFatal = function (message, allowRetry) {
    this.state = "error";
    this.clearConnectTimer();
    this.cleanupAttempt();
    this.attemptId++;
    this.setStatus(message, true, !!allowRetry);
    this.renderControls();
  };

  Player.prototype.retry = function () {
    if (this.destroyed) return;
    this.lastAttemptError = "";
    this.start();
  };

  Player.prototype.cleanupAttempt = function () {
    this.cleaning = true;
    this.clearConnectTimer();
    if (this.whepSessionURL) {
      var sessionURL = this.whepSessionURL;
      this.whepSessionURL = "";
      try {
        if (typeof fetch === "function") fetch(sessionURL, { method: "DELETE", keepalive: true }).catch(function () {});
      } catch (ignore) {}
    }
    if (this.hls) {
      try { this.hls.destroy(); } catch (ignore) {}
      this.hls = null;
    }
    if (this.mpegtsPlayer) {
      try { this.mpegtsPlayer.pause(); } catch (ignore) {}
      try { this.mpegtsPlayer.unload(); } catch (ignore) {}
      try { this.mpegtsPlayer.detachMediaElement(); } catch (ignore) {}
      try { this.mpegtsPlayer.destroy(); } catch (ignore) {}
      this.mpegtsPlayer = null;
    }
    if (this.pc) {
      var pc = this.pc;
      this.pc = null;
      try {
        pc.ontrack = null;
        pc.oniceconnectionstatechange = null;
        pc.onicecandidate = null;
        pc.close();
      } catch (ignore) {}
    }
    if (this.nativeTrackHandler && this.video) {
      try { this.video.removeEventListener("loadedmetadata", this.nativeTrackHandler); } catch (ignore) {}
      if (this.video.textTracks && this.video.textTracks.removeEventListener) {
        try { this.video.textTracks.removeEventListener("addtrack", this.nativeTrackHandler); } catch (ignore) {}
      }
    }
    this.nativeTrackHandler = null;
    var video = this.video;
    if (video) {
      try { if (video.srcObject) video.srcObject = null; } catch (ignore) {}
      try {
        if (video.getAttribute("src")) {
          video.removeAttribute("src");
          video.load();
        }
      } catch (ignore) {}
    }
    this.subtitleTracks = [];
    this.audioTracks = [];
    this.subtitleIndex = -1;
    this.audioIndex = 0;
    var self = this;
    setTimeout(function () { self.cleaning = false; }, 0);
  };

  Player.prototype.whepURL = function () {
    var params = ["mode=live"];
    if (this.selectedLayer && this.selectedLayer !== "auto") params.push("layer=" + encodeURIComponent(this.selectedLayer));
    if (this.token) params.push("token=" + encodeURIComponent(this.token));
    return this.webrtcBase + "/webrtc/whep/" + streamKeyPath(this.streamKey) + "?" + params.join("&");
  };

  Player.prototype.startWebRTC = function (gen) {
    var self = this;
    var rtc = (typeof window !== "undefined" && window.RTCPeerConnection) || (typeof RTCPeerConnection !== "undefined" ? RTCPeerConnection : null);
    if (!rtc) {
      this.failAttempt(gen, "WebRTC is not supported in this browser");
      return;
    }
    var url = this.whepURL();

    function negotiate(offerAudio) {
      if (gen !== self.attemptId || self.destroyed) return;
      var pc;
      try {
        pc = new rtc({ iceServers: [{ urls: "stun:stun.l.google.com:19302" }] });
      } catch (ignore) {
        try {
          pc = new rtc({});
        } catch (err) {
          self.failAttempt(gen, "WebRTC is unavailable: " + ((err && err.message) || err));
          return;
        }
      }
      self.pc = pc;
      var remoteStream = new MediaStream();
      try { self.video.srcObject = remoteStream; } catch (ignore) {}
      pc.ontrack = function (event) {
        if (gen !== self.attemptId) return;
        remoteStream.addTrack(event.track);
        try { self.video.srcObject = remoteStream; } catch (ignore) {}
      };
      pc.oniceconnectionstatechange = function () {
        if (gen !== self.attemptId) return;
        if (pc.iceConnectionState === "failed") self.failAttempt(gen, "WebRTC connection failed");
      };
      pc.addTransceiver("video", { direction: "recvonly" });
      if (offerAudio) pc.addTransceiver("audio", { direction: "recvonly" });

      pc.createOffer().then(function (offer) {
        return pc.setLocalDescription(offer);
      }).then(function () {
        return waitForIce(pc);
      }).then(function () {
        if (gen !== self.attemptId || self.pc !== pc) return null;
        return fetch(url, {
          method: "POST",
          headers: { "Content-Type": "application/sdp" },
          body: pc.localDescription.sdp
        });
      }).then(function (resp) {
        if (!resp) return null;
        if (resp.status === 415 && offerAudio) {
          try { pc.close(); } catch (ignore) {}
          if (self.pc === pc) self.pc = null;
          negotiate(false);
          return null;
        }
        if (resp.status === 401 || resp.status === 403) {
          throw new Error("viewer token was rejected (" + resp.status + ")");
        }
        if (resp.status !== 200 && resp.status !== 201) {
          return resp.text().then(function (text) {
            throw new Error("WHEP " + resp.status + (text ? ": " + text.trim() : ""));
          });
        }
        var location = resp.headers.get("Location") || "";
        return resp.text().then(function (sdp) { return { sdp: sdp, location: location }; });
      }).then(function (answer) {
        if (!answer || gen !== self.attemptId || self.pc !== pc) return null;
        self.whepSessionURL = resolveURL(answer.location, url);
        return pc.setRemoteDescription({ type: "answer", sdp: answer.sdp });
      }).then(function () {
        if (gen !== self.attemptId || self.pc !== pc) return;
        self.requestVideoPlay();
      }).catch(function (err) {
        if (gen !== self.attemptId) return;
        self.failAttempt(gen, (err && err.message) || String(err));
      });
    }
    negotiate(true);
  };

  Player.prototype.masterPlaylistURL = function () {
    return this.httpBase + "/" + streamKeyPath(this.streamKey) + ".m3u8";
  };

  Player.prototype.refreshAIGC = function (masterURL) {
    var self = this;
    if (typeof fetch !== "function") return;
    fetch(withToken(masterURL, this.token), { credentials: "same-origin" }).then(function (resp) {
      if (!resp.ok) return null;
      return resp.text();
    }).then(function (text) {
      if (!text || self.destroyed) return;
      var meta = parseAIGCMetadata(text);
      if (meta) self.showAIGCLabel(meta);
    }).catch(function () {});
  };

  Player.prototype.startHLS = function (gen) {
    var self = this;
    var masterURL = this.masterPlaylistURL();
    this.refreshAIGC(masterURL);

    var useHlsJS = typeof Hls !== "undefined" && typeof Hls.isSupported === "function" && Hls.isSupported();
    if (useHlsJS) {
      var hlsConfig = {
        liveDurationInfinity: true,
        enableWorker: true,
        lowLatencyMode: true,
        liveSyncDuration: 1.5,
        startFragPrefetch: true,
        maxBufferLength: 6,
        maxMaxBufferLength: 12
      };
      if (this.token) {
        var token = this.token;
        hlsConfig.xhrSetup = function (xhr, targetURL) {
          xhr.open("GET", withToken(targetURL, token), true);
        };
      }
      if (this.qoeEnabled) {
        // hls.js appends CMCD (CTA-5004) request metadata to its segment and
        // playlist requests; the server folds it into QoE aggregates with the
        // same session id as the JSON QoE beacons.
        hlsConfig.cmcd = {
          sessionId: this.sessionID,
          contentId: this.streamKey
        };
      }
      var hls = new Hls(hlsConfig);
      this.hls = hls;
      hls.on(Hls.Events.MANIFEST_PARSED, function () {
        if (gen !== self.attemptId) return;
        self.subtitleTracks = (hls.subtitleTracks || []).slice();
        self.audioTracks = (hls.audioTracks || []).slice();
        self.audioIndex = hls.audioTrack >= 0 ? hls.audioTrack : 0;
        self.renderControls();
        self.requestVideoPlay();
      });
      hls.on(Hls.Events.SUBTITLE_TRACKS_UPDATED, function () {
        if (gen !== self.attemptId) return;
        self.subtitleTracks = (hls.subtitleTracks || []).slice();
        self.renderControls();
      });
      hls.on(Hls.Events.AUDIO_TRACKS_UPDATED, function () {
        if (gen !== self.attemptId) return;
        self.audioTracks = (hls.audioTracks || []).slice();
        self.renderControls();
      });
      hls.on(Hls.Events.ERROR, function (event, data) {
        if (gen !== self.attemptId) return;
        if (!data || !data.fatal) return;
        var message = "HLS error: " + (data.details || data.type || "fatal");
        var status = data.response && data.response.code;
        if (status === 401 || status === 403) message = "viewer token was rejected (" + status + ")";
        self.failAttempt(gen, message);
      });
      hls.loadSource(masterURL);
      hls.attachMedia(this.video);
      return;
    }

    if (this.nativeHlsSupported()) {
      var video = this.video;
      this.nativeTrackHandler = function () {
        if (gen !== self.attemptId) return;
        self.syncNativeTracks();
      };
      video.addEventListener("loadedmetadata", this.nativeTrackHandler);
      if (video.textTracks && video.textTracks.addEventListener) {
        video.textTracks.addEventListener("addtrack", this.nativeTrackHandler);
      }
      video.src = withToken(masterURL, this.token);
      this.requestVideoPlay();
      return;
    }
    this.failAttempt(gen, "HLS is not supported in this browser");
  };

  Player.prototype.startFLV = function (gen) {
    var self = this;
    if (typeof mpegts === "undefined" || typeof mpegts.isSupported !== "function" || !mpegts.isSupported()) {
      this.failAttempt(gen, "FLV playback is not supported in this browser");
      return;
    }
    var url = withToken(this.httpBase + "/" + streamKeyPath(this.streamKey) + ".flv", this.token);
    var player = mpegts.createPlayer({ type: "flv", url: url, isLive: true });
    this.mpegtsPlayer = player;
    player.on(mpegts.Events.ERROR, function (type, detail, info) {
      if (gen !== self.attemptId) return;
      var reason = (info && info.msg) || (detail && detail.msg) || String(detail || type || "unknown");
      self.failAttempt(gen, "FLV error: " + reason);
    });
    player.attachMediaElement(this.video);
    player.load();
    var playResult = player.play();
    if (playResult && typeof playResult.catch === "function") {
      playResult.catch(function (err) {
        if (gen !== self.attemptId) return;
        if (err && err.name === "NotAllowedError") {
          self.setStatus("Press play to start playback", false, false);
        }
      });
    }
  };

  Player.prototype.requestVideoPlay = function () {
    var self = this;
    var video = this.video;
    if (!video || !this.autoPlay) return;
    var promise = null;
    try { promise = video.play(); } catch (ignore) {}
    if (promise && typeof promise.catch === "function") {
      promise.catch(function (err) {
        if (self.cleaning || self.destroyed) return;
        var name = err && err.name;
        if (name === "NotAllowedError") {
          self.setStatus("Press play to start playback", false, false);
        }
      });
    }
  };

  Player.prototype.destroy = function () {
    if (this.destroyed) return;
    this.sendEnded();
    this.destroyed = true;
    this.clearConnectTimer();
    if (this.sampleTimer) {
      clearInterval(this.sampleTimer);
      this.sampleTimer = null;
    }
    this.cleanupAttempt();
    var video = this.video;
    if (video) {
      try { video.pause(); } catch (ignore) {}
      video.removeEventListener("playing", this.onPlaying);
      video.removeEventListener("waiting", this.onWaiting);
      video.removeEventListener("pause", this.onPause);
      video.removeEventListener("play", this.onPlay);
      video.removeEventListener("error", this.onError);
    }
    if (typeof window !== "undefined" && window.removeEventListener) {
      window.removeEventListener("pagehide", this.onPageHide);
    }
  };

  function create(root, options) {
    return new Player(root, options);
  }

  return {
    version: VERSION,
    create: create,
    parseAIGCMetadata: parseAIGCMetadata,
    aigcFromState: aigcFromState,
    withToken: withToken,
    resolveAuthority: resolveAuthority,
    buildBase: buildBase,
    streamKeyPath: streamKeyPath,
    Player: Player
  };
});
