export type AuthInput = {account: string; password: string};
type AuthAction = "login" | "register";
type AuthField = keyof AuthInput;

export function credentialError({account, password}: AuthInput): {field: AuthField; message: string} | undefined {
  const nameLength = Array.from(account.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")).length;
  if (nameLength < 3) return {field: "account", message: "账号至少需要 3 个字符。"};
  if (nameLength > 191) return {field: "account", message: "账号最多可用 191 个字符。"};
  const passwordLength = Array.from(password).length;
  if (passwordLength < 8) return {field: "password", message: "密码至少需要 8 个字符。"};
  if (passwordLength > 128) return {field: "password", message: "密码最多可用 128 个字符。"};
}

export function authResponseMessage(status: number) {
  switch (status) {
  case 400: return "请检查账号和密码的长度。";
  case 401: return "账号或密码不正确。首次使用请先创建账号。";
  case 409: return "该账号已注册。请返回登录，或换一个账号名。";
  case 429: return "尝试次数过多，请稍后再试。";
  default: return "账号服务暂时不可用，请稍后重试。";
  }
}

export function bindAuthForm(controls: {
  form: HTMLFormElement; account: HTMLInputElement; password: HTMLInputElement;
  submit: HTMLButtonElement; switchMode: HTMLButtonElement; heading: HTMLElement; intro: HTMLElement; prompt: HTMLElement;
}, actions: {
  register(input: AuthInput): Promise<unknown>; login(input: AuthInput): Promise<string>;
  signedIn(token: string): void; notice(message: string, error?: boolean): void; errorMessage(error: unknown): string;
}) {
  let mode: AuthAction = "login";
  let busy = false;
  function setMode(next: AuthAction) {
    mode = next;
    const registering = mode === "register";
    controls.heading.textContent = registering ? "创建账号" : "登录工作区";
    controls.intro.textContent = registering ? "输入账号和密码，创建你的工作区账号。" : "使用你的账号访问素材与笔记。";
    controls.prompt.textContent = registering ? "已有账号？" : "首次使用？";
    controls.switchMode.textContent = registering ? "返回登录" : "创建账号";
    controls.submit.textContent = registering ? "注册并登录" : "登录";
    controls.password.autocomplete = registering ? "new-password" : "current-password";
    controls.account.removeAttribute("aria-invalid");
    controls.password.removeAttribute("aria-invalid");
  }
  controls.switchMode.addEventListener("click", () => {
    if (busy) return;
    setMode(mode === "login" ? "register" : "login");
    actions.notice("");
    controls.account.focus();
  });
  controls.form.addEventListener("input", () => {
    controls.account.removeAttribute("aria-invalid");
    controls.password.removeAttribute("aria-invalid");
    actions.notice("");
  });
  controls.form.addEventListener("submit", async event => {
    event.preventDefault();
    if (busy) return;
    const input = {account: controls.account.value, password: controls.password.value};
    const invalid = credentialError(input);
    if (invalid) {
      controls[invalid.field].setAttribute("aria-invalid", "true");
      actions.notice(invalid.message, true);
      controls[invalid.field].focus();
      return;
    }
    busy = true;
    controls.submit.disabled = controls.switchMode.disabled = true;
    controls.account.readOnly = controls.password.readOnly = true;
    const registering = mode === "register";
    actions.notice(registering ? "正在创建账号…" : "正在登录…");
    let created = false;
    try {
      if (registering) {
        await actions.register(input);
        created = true;
        setMode("login");
      }
      const token = await actions.login(input);
      controls.form.reset();
      actions.signedIn(token);
    } catch (error) {
      actions.notice((created ? "账号已创建，请重新登录。" : "") + actions.errorMessage(error), true);
    } finally {
      busy = false;
      controls.submit.disabled = controls.switchMode.disabled = false;
      controls.account.readOnly = controls.password.readOnly = false;
    }
  });
  controls.submit.disabled = controls.switchMode.disabled = false;
}
