// Exercised by TestJSChatClient (sdk/chat_client_script_test.go) when Node.js is
// available. It drives LiveForge.chat with a fake WebSocket and checks the
// chat REST helpers with a fake fetch.
"use strict";
const assert = require("assert");
const LiveForge = require(process.env.LIVEFORGE_SDK);

class FakeSocket {
  constructor(url) {
    this.url = url;
    this.sent = [];
    this.readyState = 1;
    FakeSocket.last = this;
  }
  send(data) {
    this.sent.push(JSON.parse(data));
  }
  close(code) {
    this.closed = code;
  }
}

const events = [];
const chat = LiveForge.chat({
  baseUrl: "https://live.example.com/",
  streamKey: "live/my show",
  token: "t.o.k",
  name: "Ann",
  WebSocket: FakeSocket,
  onWelcome: () => events.push("welcome"),
  onMessage: (message) => events.push("message:" + message.text),
  onDelete: (id) => events.push("delete:" + id),
  onProduct: (product) => events.push("product:" + (product ? product.title : "none")),
  onLikes: (total) => events.push("likes:" + total),
  onError: (err) => events.push("error:" + err.message),
});
const socket = FakeSocket.last;
assert.strictEqual(socket.url, "wss://live.example.com/chat/live/my%20show?token=t.o.k&name=Ann");

const frames = [
  { type: "welcome", client_id: "cl_1", name: "Ann", viewers: 2, likes: 5, history: [{ id: "msg_1", text: "hi" }], limits: { max_message_bytes: 500 } },
  { type: "message", message: { id: "msg_2", text: "yo" } },
  { type: "delete", id: "msg_1" },
  { type: "product", product: { title: "Shoes" } },
  { type: "product", product: null },
  { type: "likes", total: 9 },
  { type: "error", error: "rate limited; slow down" },
];
frames.forEach((frame) => socket.onmessage({ data: JSON.stringify(frame) }));
socket.onmessage({ data: "not json" });
assert.deepStrictEqual(events, [
  "welcome", "message:yo", "delete:msg_1", "product:Shoes", "product:none", "likes:9", "error:rate limited; slow down",
]);
assert.strictEqual(chat.clientId, "cl_1");
assert.strictEqual(chat.viewers, 2);
assert.strictEqual(chat.likes, 9);
assert.strictEqual(chat.product, null);
assert.strictEqual(chat.limits.max_message_bytes, 500);
assert.deepStrictEqual(chat.messages.map((message) => message.id), ["msg_2"]);

chat.send("hello");
chat.like(3);
chat.like(0);
assert.deepStrictEqual(socket.sent, [
  { type: "message", text: "hello" },
  { type: "like", count: 3 },
  { type: "like", count: 1 },
]);
socket.readyState = 3;
assert.throws(() => chat.send("late"), /not connected/);
chat.close();
assert.strictEqual(socket.closed, 1000);

assert.strictEqual(LiveForge.chatURL("http://127.0.0.1:8090", "live/demo"), "ws://127.0.0.1:8090/chat/live/demo");
assert.throws(() => LiveForge.chat({ baseUrl: "http://127.0.0.1", WebSocket: FakeSocket }), /streamKey is required/);

const calls = [];
const client = LiveForge.client({
  baseUrl: "http://127.0.0.1:8090",
  token: "operator-token",
  fetch: (url, init) => {
    calls.push([url, init.method, init.headers.Authorization, JSON.parse(init.body)]);
    const body = url.endsWith("/tokens")
      ? { token: "c.h.t", stream_key: "live/demo", action: "chat", expires_in: 60 }
      : { id: "msg_3", kind: "bot", text: "Welcome" };
    return Promise.resolve({ ok: true, status: 201, statusText: "Created", text: () => Promise.resolve(JSON.stringify(body)) });
  },
});
assert.strictEqual(client.chatURL("live/demo", { token: "abc" }), "ws://127.0.0.1:8090/chat/live/demo?token=abc");
client.postChatMessage("live/demo", "Welcome", { name: "Host" })
  .then((message) => {
    assert.strictEqual(message.id, "msg_3");
    assert.deepStrictEqual(calls[0], ["http://127.0.0.1:8090/api/v1/chat/streams/live/demo", "POST", "Bearer operator-token", { text: "Welcome", name: "Host" }]);
    return client.createChatToken("live/demo", { ttlSeconds: 60 });
  })
  .then((token) => {
    assert.strictEqual(token.action, "chat");
    assert.deepStrictEqual(calls[1], ["http://127.0.0.1:8090/api/v1/chat/tokens", "POST", "Bearer operator-token", { stream_key: "live/demo", ttl_seconds: 60 }]);
    console.log("ok");
  })
  .catch((err) => {
    console.error(err);
    process.exit(1);
  });
