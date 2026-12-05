import assert from "node:assert/strict";
import test from "node:test";
import {authResponseMessage, bindAuthForm, credentialError} from "../dist/auth.js";

const valid = {account: "林同学", password: "🐱".repeat(8)};

test("credential checks follow API character limits, not UTF-16 lengths", () => {
  assert.equal(credentialError(valid), undefined);
  assert.equal(credentialError({...valid, password: "🐱".repeat(12)}), undefined);
  assert.equal(credentialError({account: " " + "𠮷".repeat(191) + " ", password: " ".repeat(128)}), undefined);
  for (const account of [" 林林 ", "𠮷".repeat(192)]) {
    assert.equal(credentialError({...valid, account}).field, "account");
  }
  for (const password of ["1234567", "🐱".repeat(7), "🐱".repeat(129)]) {
    assert.equal(credentialError({...valid, password}).field, "password");
  }
});

function authFixture(overrides = {}) {
  const handlers = {};
  const controls = {};
  for (const id of ["form", "account", "password", "submit", "switchMode", "heading", "intro", "prompt"]) {
    controls[id] = {
      addEventListener(type, listener) { handlers[id + "." + type] = listener; },
      setAttribute() {}, removeAttribute() {}, focus() {}, reset() {},
    };
  }
  Object.assign(controls.account, {value: valid.account});
  Object.assign(controls.password, {value: valid.password});
  const calls = [];
  const messages = [];
  bindAuthForm(controls, {
    register: async input => { calls.push("register"); assert.deepEqual(input, valid); },
    login: async input => { calls.push("login"); assert.deepEqual(input, valid); return "session-token"; },
    signedIn: token => calls.push(token),
    notice: message => messages.push(message),
    errorMessage: error => error.message,
    ...overrides,
  });
  return {controls, calls, messages, submit: () => handlers["form.submit"]({preventDefault() {}}),
    switchMode: () => handlers["switchMode.click"]()};
}

test("submitting with Enter uses the selected action and only creates an account on registration", async () => {
  const login = authFixture();
  await login.submit();
  assert.deepEqual(login.calls, ["login", "session-token"]);
  const register = authFixture();
  register.switchMode();
  assert.equal(register.controls.password.autocomplete, "new-password");
  await register.submit();
  assert.deepEqual(register.calls, ["register", "login", "session-token"]);
  assert.equal(register.controls.password.autocomplete, "current-password");
});

test("rejects a short password before requesting login and allows correction", async () => {
  const fixture = authFixture();
  fixture.controls.password.value = "1234567";
  await fixture.submit();
  assert.deepEqual(fixture.calls, []);
  assert.equal(fixture.messages.at(-1), "密码至少需要 8 个字符。");
  fixture.controls.password.value = valid.password;
  await fixture.submit();
  assert.deepEqual(fixture.calls, ["login", "session-token"]);
});

test("a failed login after creating an account retries only login", async () => {
  let loginCalls = 0;
  const fixture = authFixture({login: async () => {
    if (++loginCalls === 1) throw new Error("网络连接失败。");
    return "session-token";
  }});
  fixture.switchMode();
  await fixture.submit();
  assert.match(fixture.messages.at(-1), /账号已创建/);
  await fixture.submit();
  assert.deepEqual(fixture.calls, ["register", "session-token"]);
  assert.equal(loginCalls, 2);
});

test("login and registration errors explain the next action in Chinese", () => {
  assert.match(authResponseMessage(401), /账号或密码不正确/);
  assert.match(authResponseMessage(409), /返回登录/);
  assert.match(authResponseMessage(503), /稍后重试/);
});
