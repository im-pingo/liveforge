/*! LiveForge JS SDK 1.0.0 - REST client, WHIP publisher, viewer chat, and webhook verifier.
 * Works in browsers and Node.js 18+ (global fetch required).
 */
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory();
  } else {
    root.LiveForge = factory();
  }
})(typeof globalThis !== "undefined" ? globalThis : this, function () {
  "use strict";

  var VERSION = "1.0.0";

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

  function LiveForgeError(message, status, body) {
    Error.call(this, message);
    this.name = "LiveForgeError";
    this.message = message;
    this.status = status || 0;
    this.body = body;
    if (Error.captureStackTrace) Error.captureStackTrace(this, LiveForgeError);
  }
  LiveForgeError.prototype = Object.create(Error.prototype);
  LiveForgeError.prototype.constructor = LiveForgeError;

  function resolveFetch(custom) {
    if (typeof custom === "function") return custom;
    if (typeof fetch === "function") return fetch;
    throw new LiveForgeError("fetch is not available; pass options.fetch", 0, null);
  }

  function resolveBaseURL(options) {
    if (options.baseUrl) return trimSlash(options.baseUrl);
    if (typeof location !== "undefined" && location && location.origin) return trimSlash(location.origin);
    return "";
  }

  function parseEnvelope(payload) {
    if (!payload || typeof payload !== "object") return payload;
    if (Object.prototype.hasOwnProperty.call(payload, "code") && Object.prototype.hasOwnProperty.call(payload, "message")) {
      if (payload.code !== 0) {
        throw new LiveForgeError(payload.message || "request failed", payload.code, payload);
      }
      return payload.data;
    }
    return payload;
  }

  function Client(options) {
    options = options || {};
    this.baseUrl = resolveBaseURL(options);
    this.token = options.token ? String(options.token) : "";
    this.fetchImpl = resolveFetch(options.fetch);
    this.headers = options.headers || {};
  }

  Client.prototype.request = function (method, pathname, options) {
    options = options || {};
    var self = this;
    var url = this.baseUrl + pathname;
    if (options.query) {
      var parts = [];
      for (var key in options.query) {
        if (!Object.prototype.hasOwnProperty.call(options.query, key)) continue;
        var value = options.query[key];
        if (value === undefined || value === null || value === "") continue;
        parts.push(encodeURIComponent(key) + "=" + encodeURIComponent(value));
      }
      if (parts.length) url += (url.indexOf("?") >= 0 ? "&" : "?") + parts.join("&");
    }
    var headers = { "Accept": "application/json" };
    var name;
    for (name in this.headers) {
      if (Object.prototype.hasOwnProperty.call(this.headers, name)) headers[name] = this.headers[name];
    }
    if (this.token) headers["Authorization"] = "Bearer " + this.token;
    if (options.body !== undefined) headers["Content-Type"] = "application/json";
    var init = { method: method, headers: headers };
    if (options.body !== undefined) init.body = JSON.stringify(options.body);
    return this.fetchImpl(url, init).then(function (resp) {
      return resp.text().then(function (text) {
        var payload = null;
        if (text) {
          try {
            payload = JSON.parse(text);
          } catch (ignore) {
            payload = text;
          }
        }
        if (!resp.ok) {
          var message = payload && typeof payload === "object" ? (payload.message || resp.statusText) : (payload || resp.statusText);
          throw new LiveForgeError(message || "request failed", resp.status, payload);
        }
        return parseEnvelope(payload);
      });
    });
  };

  Client.prototype.health = function () {
    return this.request("GET", "/api/v1/server/health");
  };

  Client.prototype.serverInfo = function () {
    return this.request("GET", "/api/v1/server/info");
  };

  Client.prototype.serverStats = function () {
    return this.request("GET", "/api/v1/server/stats");
  };

  Client.prototype.listStreams = function () {
    return this.request("GET", "/api/v1/streams");
  };

  Client.prototype.getStream = function (streamKey) {
    if (!streamKey) throw new LiveForgeError("streamKey is required", 0, null);
    return this.request("GET", "/api/v1/streams/" + streamKeyPath(streamKey));
  };

  Client.prototype.createWatchToken = function (streamKey, options) {
    options = options || {};
    if (!streamKey) throw new LiveForgeError("streamKey is required", 0, null);
    var body = { stream_key: String(streamKey) };
    if (options.ttlSeconds) body.ttl_seconds = options.ttlSeconds;
    return this.request("POST", "/api/v1/watch/tokens", { body: body });
  };

  Client.prototype.qoeSummary = function (options) {
    options = options || {};
    return this.request("GET", "/api/v1/qoe/summary", { query: { stream_key: options.streamKey } });
  };

  Client.prototype.reportQoE = function (report) {
    if (!report || !report.stream_key || !report.session_id || !report.event) {
      throw new LiveForgeError("report requires stream_key, session_id and event", 0, null);
    }
    return this.request("POST", "/api/v1/qoe", { body: report });
  };

  Client.prototype.watchURL = function (streamKey, options) {
    options = options || {};
    var url = this.baseUrl + "/watch/" + streamKeyPath(streamKey);
    if (options.token) url = appendQuery(url, "token", options.token);
    if (options.layer) url = appendQuery(url, "layer", options.layer);
    if (options.protocol) url = appendQuery(url, "protocol", options.protocol);
    return url;
  };

  Client.prototype.createChatToken = function (streamKey, options) {
    options = options || {};
    if (!streamKey) throw new LiveForgeError("streamKey is required", 0, null);
    var body = { stream_key: String(streamKey) };
    if (options.ttlSeconds) body.ttl_seconds = options.ttlSeconds;
    return this.request("POST", "/api/v1/chat/tokens", { body: body });
  };

  // postChatMessage broadcasts a bot (default) or system message to a stream's
  // chat room; it requires the chat:write permission.
  Client.prototype.postChatMessage = function (streamKey, text, options) {
    options = options || {};
    if (!streamKey) throw new LiveForgeError("streamKey is required", 0, null);
    var body = { text: String(text || "") };
    if (options.name) body.name = String(options.name);
    if (options.kind) body.kind = String(options.kind);
    return this.request("POST", "/api/v1/chat/streams/" + streamKeyPath(streamKey), { body: body });
  };

  Client.prototype.chatURL = function (streamKey, options) {
    return chatURL(this.baseUrl, streamKey, options);
  };

  Client.prototype.embedURL = function (streamKey, options) {
    options = options || {};
    var url = this.baseUrl + "/embed/" + streamKeyPath(streamKey);
    if (options.token) url = appendQuery(url, "token", options.token);
    if (options.layer) url = appendQuery(url, "layer", options.layer);
    if (options.protocol) url = appendQuery(url, "protocol", options.protocol);
    return url;
  };

  function client(options) {
    return new Client(options);
  }

  // chatURL returns the viewer chat WebSocket URL (ws:// or wss://).
  function chatURL(baseUrl, streamKey, options) {
    options = options || {};
    if (!streamKey) throw new LiveForgeError("streamKey is required", 0, null);
    var url = trimSlash(baseUrl).replace(/^http/i, "ws") + "/chat/" + streamKeyPath(streamKey);
    if (options.token) url = appendQuery(url, "token", options.token);
    if (options.name) url = appendQuery(url, "name", options.name);
    return url;
  }

  var CHAT_HISTORY_LIMIT = 200;

  // ChatClient wraps one viewer chat WebSocket. It keeps the latest messages,
  // like total, and pinned product, and calls the optional handlers onWelcome,
  // onMessage, onDelete, onProduct, onLikes, onError, and onClose.
  function ChatClient(socket, handlers) {
    var self = this;
    this.socket = socket;
    this.handlers = handlers || {};
    this.clientId = "";
    this.name = "";
    this.viewers = 0;
    this.likes = 0;
    this.product = null;
    this.limits = {};
    this.messages = [];
    socket.onmessage = function (event) {
      var frame;
      try {
        frame = JSON.parse(event.data);
      } catch (ignore) {
        return;
      }
      if (frame && typeof frame === "object") self._handle(frame);
    };
    socket.onclose = function (event) {
      self._call("onClose", event);
    };
    socket.onerror = function () {
      self._call("onError", new LiveForgeError("chat connection error", 0, null));
    };
  }

  ChatClient.prototype._call = function (name, value) {
    var handler = this.handlers[name];
    if (typeof handler === "function") handler(value, this);
  };

  ChatClient.prototype._handle = function (frame) {
    switch (frame.type) {
      case "welcome":
        this.clientId = frame.client_id || "";
        this.name = frame.name || "";
        this.viewers = frame.viewers || 0;
        this.likes = frame.likes || 0;
        this.product = frame.product || null;
        this.limits = frame.limits || {};
        this.messages = Array.isArray(frame.history) ? frame.history.slice(-CHAT_HISTORY_LIMIT) : [];
        this._call("onWelcome", frame);
        break;
      case "message":
        if (!frame.message) return;
        this.messages.push(frame.message);
        if (this.messages.length > CHAT_HISTORY_LIMIT) this.messages.shift();
        this._call("onMessage", frame.message);
        break;
      case "delete":
        this.messages = this.messages.filter(function (message) { return message.id !== frame.id; });
        this._call("onDelete", frame.id);
        break;
      case "product":
        this.product = frame.product || null;
        this._call("onProduct", this.product);
        break;
      case "likes":
        this.likes = frame.total || 0;
        this._call("onLikes", this.likes);
        break;
      case "error":
        this._call("onError", new LiveForgeError(frame.error || "chat error", 0, frame));
        break;
    }
  };

  ChatClient.prototype._send = function (frame) {
    if (this.socket.readyState !== 1) throw new LiveForgeError("chat is not connected", 0, null);
    this.socket.send(JSON.stringify(frame));
  };

  ChatClient.prototype.send = function (text) {
    this._send({ type: "message", text: String(text || "") });
  };

  ChatClient.prototype.like = function (count) {
    var value = Math.floor(Number(count) || 1);
    this._send({ type: "like", count: value > 0 ? value : 1 });
  };

  ChatClient.prototype.close = function () {
    try {
      this.socket.close(1000);
    } catch (ignore) {}
  };

  // chat connects to a stream's viewer chat. Pass options.token when
  // chat.access is "signed". Works in browsers and in Node.js with a global
  // WebSocket or options.WebSocket.
  function chat(options) {
    options = options || {};
    if (!options.streamKey) throw new LiveForgeError("streamKey is required", 0, null);
    var Socket = options.WebSocket || (typeof WebSocket !== "undefined" ? WebSocket : null);
    if (!Socket) throw new LiveForgeError("WebSocket is not available; pass options.WebSocket", 0, null);
    var baseUrl = resolveBaseURL(options);
    if (!baseUrl) throw new LiveForgeError("baseUrl is required", 0, null);
    return new ChatClient(new Socket(chatURL(baseUrl, options.streamKey, options)), options);
  }

  function randomHex(bytes) {
    var length = bytes || 16;
    if (typeof crypto !== "undefined" && crypto.getRandomValues) {
      var buffer = new Uint8Array(length);
      crypto.getRandomValues(buffer);
      var hex = "";
      for (var i = 0; i < buffer.length; i++) hex += ("0" + buffer[i].toString(16)).slice(-2);
      return hex;
    }
    var out = "";
    while (out.length < length * 2) out += Math.random().toString(16).slice(2);
    return out.slice(0, length * 2);
  }

  // publish starts a WHIP session from the local camera/microphone (browsers only).
  // Returns a session with the peer connection, the local MediaStream, and close().
  function publish(options) {
    options = options || {};
    if (!options.streamKey) return Promise.reject(new LiveForgeError("streamKey is required", 0, null));
    var rtc = (typeof RTCPeerConnection !== "undefined" ? RTCPeerConnection : null);
    if (!rtc) return Promise.reject(new LiveForgeError("RTCPeerConnection is not available", 0, null));
    var media = navigator.mediaDevices;
    if (!media || typeof media.getUserMedia !== "function") {
      return Promise.reject(new LiveForgeError("getUserMedia is not available", 0, null));
    }
    var baseUrl = trimSlash(options.baseUrl || (typeof location !== "undefined" ? location.origin : ""));
    if (!baseUrl) return Promise.reject(new LiveForgeError("baseUrl is required", 0, null));
    var constraints = options.constraints || { audio: true, video: true };
    var pc = new rtc(options.rtcConfig || {});
    var session = { pc: pc, stream: null, sessionUrl: "", close: null };
    return media.getUserMedia(constraints).then(function (stream) {
      session.stream = stream;
      stream.getTracks().forEach(function (track) {
        pc.addTrack(track, stream);
      });
      return pc.createOffer();
    }).then(function (offer) {
      return pc.setLocalDescription(offer);
    }).then(function () {
      var url = baseUrl + "/webrtc/whip/" + streamKeyPath(options.streamKey);
      var params = [];
      if (options.token) params.push("token=" + encodeURIComponent(options.token));
      if (params.length) url += "?" + params.join("&");
      var headers = { "Content-Type": "application/sdp" };
      if (options.token) headers["Authorization"] = "Bearer " + options.token;
      return fetch(url, { method: "POST", headers: headers, body: pc.localDescription.sdp });
    }).then(function (resp) {
      return resp.text().then(function (sdp) {
        if (resp.status !== 201 && resp.status !== 200) {
          throw new LiveForgeError(sdp || ("WHIP " + resp.status), resp.status, sdp);
        }
        session.sessionUrl = resp.headers.get("Location") || "";
        return pc.setRemoteDescription({ type: "answer", sdp: sdp });
      });
    }).then(function () {
      session.close = function () {
        if (session.stream) {
          session.stream.getTracks().forEach(function (track) { track.stop(); });
        }
        if (session.sessionUrl && typeof fetch === "function") {
          fetch(session.sessionUrl, { method: "DELETE" }).catch(function () {});
        } else if (session.sessionUrl) {
          try { fetch(session.sessionUrl, { method: "DELETE" }); } catch (ignore) {}
        }
        try { pc.close(); } catch (ignore) {}
      };
      return session;
    }).catch(function (err) {
      if (session.stream) session.stream.getTracks().forEach(function (track) { track.stop(); });
      try { pc.close(); } catch (ignore) {}
      throw err;
    });
  }

  function hexToBytes(hex) {
    var clean = String(hex || "").trim().toLowerCase();
    if (clean.length % 2 !== 0 || /[^0-9a-f]/.test(clean)) return null;
    var bytes = new Uint8Array(clean.length / 2);
    for (var i = 0; i < bytes.length; i++) bytes[i] = parseInt(clean.substr(i * 2, 2), 16);
    return bytes;
  }

  function bytesToHex(bytes) {
    var hex = "";
    for (var i = 0; i < bytes.length; i++) hex += ("0" + bytes[i].toString(16)).slice(-2);
    return hex;
  }

  function timingSafeEqual(a, b) {
    var length = Math.max(a.length, b.length);
    var diff = a.length ^ b.length;
    for (var i = 0; i < length; i++) {
      diff |= (a.charCodeAt(i % a.length || 0) || 0) ^ (b.charCodeAt(i % b.length || 0) || 0);
    }
    return diff === 0;
  }

  // verifyWebhook recomputes X-Signature (hex HMAC-SHA256 of the raw body) and
  // compares it with the header value. Resolves to true/false.
  function verifyWebhook(secret, body, signature) {
    if (!secret) return Promise.reject(new LiveForgeError("secret is required", 0, null));
    var expected = hexToBytes(signature);
    if (!expected) return Promise.resolve(false);
    var bytes = typeof body === "string" ? new TextEncoder().encode(body) : body;
    if (!(bytes instanceof Uint8Array)) bytes = new TextEncoder().encode(String(body));
    var subtle = (typeof crypto !== "undefined" && crypto.subtle) || null;
    if (!subtle) return Promise.reject(new LiveForgeError("WebCrypto is not available", 0, null));
    var keyBytes = new TextEncoder().encode(String(secret));
    return subtle.importKey("raw", keyBytes, { name: "HMAC", hash: "SHA-256" }, false, ["sign"]).then(function (key) {
      return subtle.sign("HMAC", key, bytes);
    }).then(function (digest) {
      return timingSafeEqual(bytesToHex(new Uint8Array(digest)), bytesToHex(expected));
    });
  }

  return {
    version: VERSION,
    client: client,
    Client: Client,
    publish: publish,
    chat: chat,
    ChatClient: ChatClient,
    chatURL: chatURL,
    verifyWebhook: verifyWebhook,
    streamKeyPath: streamKeyPath,
    LiveForgeError: LiveForgeError
  };
});
