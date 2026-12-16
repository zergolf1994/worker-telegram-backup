"use strict";
(() => {
  const panel = byId("accounts-dialog"), login = byId("sign-in");
  const storage = byId("storage-select"), check = byId("check-access");
  const jobs = { upload:"อัปโหลด", download:"ดาวน์โหลด", stream:"สตรีม", delete:"ลบ" };
  let draft, checking = false, rendered;
  const save = byId("save-accounts");
  let snapshot, previousTime, loading = false, saving = false, timer;
  const states = { online: "ออนไลน์", connecting: "กำลังเชื่อมต่อ", expired: "ต้องเข้าสู่ระบบใหม่", offline: "ออฟไลน์" };
  const user = id => snapshot.accounts.find(a => a.id === Number(id));
  const title = c => c.title + " · " + c.id;

  async function post(path, body) {
    const res = await fetch("/api/accounts/" + path, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body)
    });
    const result = await res.json();
    if (!res.ok) throw new Error(result.error || "ดำเนินการไม่สำเร็จ");
    return result;
  }
  function message(text = "") {
    byId("account-error").textContent = text;
    byId("account-error").hidden = !text;
  }
  const channel = (a, id) => a.channels.find(c => c.id === id);
  const storageIssue = (a, id) => a.storageIssues?.[id] || "";
  const available = a => a.state === "online" && !a.checkFailed;
  const can = (a, job) => available(a) && !!channel(a, draft.storage)?.allowed[job];

  function effective(a) {
    if (!available(a) && draft.storage === snapshot.settings.storage)
      return snapshot.settings.roles[a.id] || {};
    return Object.fromEntries(Object.keys(jobs).map(job =>
      [job, can(a, job) && !!draft.roles[a.id]?.[job]]));
  }
  function totals() {
    const pool = byId("pool-summary");
    pool.replaceChildren(node("b", "", "พร้อมสุ่ม"));
    let enabled = false;
    for (const [job, name] of Object.entries(jobs)) {
      const list = snapshot.accounts.filter(a => can(a, job) && draft.roles[a.id]?.[job]);
      enabled ||= list.length > 0;
      const n = list.filter(a => !a.retry).length;
      pool.append(node("span", n ? "" : "access-issue", name + " " + n));
    }
    save.disabled = saving || checking || !draft.storage || !draft.main || !enabled;
    check.disabled = checking || saving || !snapshot.accounts.length;
    storage.disabled = checking || saving;
    byId("bot-storage-form").querySelector("button").disabled = checking || saving ||
      !snapshot.accounts.some(a => a.bot && a.state === "online" && !a.retry);
    byId("access-hint").textContent = !snapshot.accounts.length
      ? "เริ่มด้วยการเพิ่มบัญชี Telegram แล้วเลือกแชนแนลส่วนตัวที่ปิดการลบอัตโนมัติ"
      : !draft.storage ? "เลือกแชนแนลส่วนตัวที่ปิดการลบอัตโนมัติ แล้วเลือกงานที่ต้องการให้แต่ละบัญชีทำ"
      : !enabled ? "เปิดงานอย่างน้อยหนึ่งรายการในบัญชีที่เข้าถึง Storage ได้"
      : "สุ่มบัญชีที่พร้อมเมื่อเริ่มงาน ใช้บัญชีเดียวตลอดทุกส่วนของไฟล์ บัญชีหลักใช้ตรวจ DC และจะรับเฉพาะงานที่เปิดไว้";
  }
  async function action(path, a, trigger) {
    if (path === "forget" && !confirm("นำ " + a.name + " ออกจาก Worker ในเครื่องนี้ใช่ไหม? ไฟล์ใน Telegram ยังคงอยู่" +
      (a.bot ? "" : " หากต้องการเพิกถอนเซสชัน ให้ไปที่อุปกรณ์ใน Telegram"))) return;
    trigger.disabled = true;
    message();
    try {
      await post(path, { id: a.id });
      await sync(true);
      notice(path === "forget" ? "นำบัญชีออกจากเครื่องแล้ว" : "อัปเดตบัญชีแล้ว");
    } catch (e) { message(e.message); }
    finally { trigger.disabled = false; }
  }
  function entry(a) {
    const main = a.id === draft.main;
    const ch = channel(a, draft.storage);
    const issue = storageIssue(a, draft.storage);
    const row = node("section", "account-entry" + (main ? " is-main" : ""));
    row.dataset.account = a.id;
    const identity = node("div", "identity-line");
    const name = node("div", "account-name");
    name.append(node("bdi", "", a.name), node("span", "account-id", a.userId || "#" + a.id));
    if (a.bot) name.append(node("span", "bot-badge", "Bot"));
    if (main) name.append(node("span", "main-badge", "บัญชีหลัก"));
    const tools = node("div", "account-tools");
    const primary = node("label", "main-choice");
    const radio = node("input");
    radio.type = "radio";
    radio.name = "main";
    radio.checked = main;
    radio.disabled = saving;
    radio.setAttribute("aria-label", "ตั้ง " + a.name + " เป็นบัญชีหลัก");
    radio.onchange = () => { draft.main = a.id; renderAccounts(false); };
    primary.append(radio, main ? "หลัก" : "ตั้งเป็นหลัก");
    tools.append(primary);
    const reload = button(a.state === "offline" ? "เชื่อมต่อ" : "", "refresh", "quiet", () => action("refresh", a, reload));
    reload.title = "รีเฟรช " + a.name;
    reload.setAttribute("aria-label", reload.title);
    reload.disabled = checking || a.retry > 0 || a.state === "connecting";
    if (a.state === "expired") tools.append(button("เข้าสู่ระบบ", "", "", () => begin(a.bot ? "bot" : "start")));
    else tools.append(reload);
    if (a.id !== snapshot.settings.main) {
      const remove = button("นำออก", "", "quiet", () => action("forget", a, remove));
      tools.append(remove);
    }
    identity.append(name, tools);
    const status = node("div", "access-line");
    const access = !draft.storage ? "รอเลือก Storage"
      : !available(a) ? "ยังตรวจสิทธิ์ไม่ได้"
      : !ch ? "เข้าไม่ถึง Storage"
      : "เข้าถึงได้ · " + (ch.owner ? "เจ้าของแชนแนล" : ch.admin ? "ผู้ดูแล" : "สมาชิก");
    const tag = node("span", available(a) && ch ? "access-ok" : "access-issue", access);
    tag.title = a.checked ? "ตรวจล่าสุด " + new Date(a.checked * 1000).toLocaleTimeString("th-TH") : "";
    status.append(tag, node("span", a.retry ? "access-issue" : "", a.retry ? "รอ " + a.retry + " วินาที" :
      states[a.state] + (a.dc ? " · DC" + a.dc : "")), node("span", "account-rate"));
    const inspect = button("ตรวจ DC", "dc", "account-dc", () => showAccountDC(a));
    inspect.disabled = a.state !== "online" || !!a.retry;
    inspect.setAttribute("aria-label", "ตรวจ DC ของ " + a.name);
    status.insertBefore(inspect, status.lastElementChild);
    const grid = node("div", "role-grid");
    for (const [key, text] of Object.entries(jobs)) {
      const wrapper = node("label");
      const input = node("input");
      input.type = "checkbox";
      input.dataset.job = key;
      input.setAttribute("aria-label", a.name + " " + text);
      input.checked = !!effective(a)[key];
      input.disabled = !can(a, key) || saving;
      if (input.disabled) wrapper.title = "บัญชีนี้ไม่มีสิทธิ์หรือยังตรวจสอบไม่ได้";
      input.onchange = () => {
        draft.roles[a.id] ||= {};
        draft.roles[a.id][key] = input.checked;
        totals();
      };
      wrapper.append(input, text);
      grid.append(wrapper);
    }
    row.append(identity, status, grid);
    if (draft.storage && issue) {
      row.append(node("div", "role-note", issue));
    } else if (draft.storage && available(a) && (!ch || !ch.allowed.upload)) {
      const reason = !ch ? "ตรวจว่าเป็นสมาชิกแชนแนลส่วนตัวและปิดการลบอัตโนมัติ จากนั้นกดตรวจสิทธิ์"
        : ch.allowed.delete ? "ยังขาดสิทธิ์โพสต์ (Post Messages) สำหรับอัปโหลด"
        : ch.canPost ? "ยังขาดสิทธิ์ลบ (Delete Messages of Others) สำหรับอัปโหลด"
        : "การอัปโหลดต้องมีสิทธิ์โพสต์และลบข้อความ เพื่อเก็บกวาดส่วนที่ส่งไม่ครบ";
      row.append(node("div", "role-note", reason));
    }
    return row;
  }
  function renderAccounts(reset) {
    const s = snapshot.settings;
    if (reset || !draft) {
      draft = structuredClone(s);
      rendered = "";
    }
    if (!user(draft.main)) draft.main = snapshot.accounts[0]?.id || 0;
    const choices = new Map();
    for (const a of snapshot.accounts) {
      for (const c of a.channels) choices.set(c.id, title(c));
    }
    if (draft.storage && !choices.has(draft.storage)) choices.set(draft.storage, "รอตรวจสิทธิ์ · " + draft.storage);
    const list = [["", "เลือกแชนแนล Storage"], ...choices];
    if (storage.dataset.items !== JSON.stringify(list)) {
      storage.replaceChildren(...list.map(([id, text]) => new Option(text, String(id))));
      storage.dataset.items = JSON.stringify(list);
    }
    storage.value = draft.storage ? String(draft.storage) : "";
    byId("account-count").textContent = "บัญชี Telegram · " + snapshot.accounts.length;
    byId("bot-storage").hidden = !snapshot.accounts.some(a => a.bot);
    const signature = JSON.stringify([draft.main, draft.storage, saving, checking, snapshot.accounts.map(
      a => [a.id, a.bot, a.name, a.userId, a.state, a.retry, a.dc, a.checked, a.checkFailed, storageIssue(a, draft.storage), channel(a, draft.storage)])]);
    if (signature !== rendered) {
      byId("account-list").replaceChildren(...snapshot.accounts.map(entry));
      rendered = signature;
    }
    document.querySelectorAll(".account-entry").forEach(el => {
      const a = user(el.dataset.account);
      el.querySelector(".account-rate").textContent = "↑ " + bytes(a.upRate || 0) + "/s   ↓ " + bytes(a.downRate || 0) + "/s";
    });
    totals();
  }
  function summary() {
    const s = snapshot.settings;
    const bar = byId("account-summary");
    bar.replaceChildren();
    const fact = (key, val) => {
      const el = node("span", "", key + " ");
      el.append(node("b", "", val));
      bar.append(el);
    };
    if (!s.storage) bar.textContent = "เพิ่มบัญชีและเลือก Storage เพื่อเริ่มสำรองไฟล์";
    else {
      fact("Storage", snapshot.accounts.map(a => channel(a, s.storage)).find(Boolean)?.title || s.storage);
      fact("บัญชีหลัก", user(s.main)?.name || "—");
      for (const [key, text] of Object.entries(jobs)) fact(text, snapshot.pool[key]);
    }
    const changed = JSON.stringify(snapshot.pool) !== JSON.stringify(state.pool);
    state.pool = snapshot.pool;
    state.canWrite = snapshot.canWrite;
    state.uploadDCs = snapshot.accounts.filter(a => available(a) && !a.retry &&
      s.roles[a.id]?.upload && channel(a, s.storage)?.allowed.upload).map(a => a.dc);
    state.mainAccount = s.main;
    state.currentDC = user(s.main)?.dc || 0;
    if (changed) render();
    dcLabel();
    updateUploadControls();
  }
  async function checkAll() {
    if (checking) return;
    checking = true;
    message();
    check.lastChild.textContent = "กำลังตรวจ…";
    renderAccounts(false);
    try {
      await post("check", { storage: draft.storage });
      await sync(true, true);
      if (snapshot.accounts.some(a => storageIssue(a, draft.storage))) message("พบปัญหาการเข้าถึง ดูรายละเอียดใต้บัญชีที่มีปัญหา");
      else if (snapshot.accounts.some(a => !available(a) || a.retry)) message("ตรวจได้เฉพาะบัญชีออนไลน์ที่ไม่ติดเวลารอ ลองตรวจอีกครั้งเมื่อบัญชีพร้อม");
      else notice("ตรวจสิทธิ์กับ Telegram แล้ว");
    } catch (e) { message(e.message); }
    finally {
      checking = false;
      check.lastChild.textContent = "ตรวจสิทธิ์";
      renderAccounts(false);
    }
  }
  check.onclick = checkAll;
  byId("bot-storage-form").onsubmit = async event => {
    event.preventDefault();
    if (checking || saving) return;
    const raw = byId("bot-channel-id").value.trim();
    let id = /^-?\d+$/.test(raw) ? Number(raw) : NaN;
    if (id < -1000000000000) id = -id - 1000000000000;
    if (!Number.isSafeInteger(id) || id <= 0 || id >= 1e12)
      return message("กรอก Channel ID เป็นตัวเลข เช่น 1234567890 หรือ -1001234567890");
    if (draft.storage !== id) {
      draft.storage = id;
      draft.roles = id === snapshot.settings.storage ? structuredClone(snapshot.settings.roles) : {};
    }
    await checkAll();
    if (snapshot.accounts.some(a => a.bot && available(a) && channel(a, id))) {
      byId("bot-storage").open = false;
      byId("bot-channel-id").value = "";
    } else if (byId("account-error").hidden) {
      message("ยังยืนยันแชนแนลนี้ไม่ได้ ตรวจรายละเอียดใต้ชื่อ Bot แล้วลองอีกครั้ง");
    }
  };
  storage.onchange = () => {
    draft.storage = Number(storage.value);
    draft.roles = draft.storage === snapshot.settings.storage ? structuredClone(snapshot.settings.roles) : {};
    if (draft.storage && draft.storage !== snapshot.settings.storage) {
      for (const a of snapshot.accounts) draft.roles[a.id] = { ...channel(a, draft.storage)?.allowed };
    }
    renderAccounts(false);
    if (draft.storage) checkAll();
  };
  async function sync(reset = false, keepDraft = false) {
    if (state.mode !== "telegram" || (loading && !reset)) return;
    const version = ++sync.version;
    loading = true;
    byId("account-bar").hidden = false;
    try {
      const result = await api("/api/accounts");
      if (version !== sync.version) return;
      const now = performance.now();
      for (const a of result.accounts) {
        const before = snapshot && user(a.id);
        if (before && now > previousTime) {
          const dt = (now - previousTime) / 1000;
          a.upRate = Math.max(0, (a.uploaded - before.uploaded) / dt);
          a.downRate = Math.max(0, (a.downloaded - before.downloaded) / dt);
        }
      }
      const changed = snapshot && JSON.stringify(result.settings) !== JSON.stringify(snapshot.settings);
      snapshot = result;
      previousTime = now;
      summary();
      if (panel.open) renderAccounts((reset && !keepDraft) || changed);
      if (changed && !saving) await refresh();
    } catch (e) {
      if (panel.open) message(e.message);
      else byId("account-summary").textContent = "ตรวจบัญชีไม่ได้ ลองกดรีเฟรช";
    } finally {
      if (version === sync.version) {
        loading = false;
        clearTimeout(timer);
        timer = setTimeout(() => sync(), panel.open || snapshot?.accounts.some(a => a.state === "connecting") ? 2000 : 12000);
      }
    }
  }
  sync.version = 0;
  document.addEventListener("files-loaded", () => sync());
  document.querySelectorAll("[data-channel]").forEach(b => b.addEventListener("click", () => { if (snapshot) summary(); }));
  byId("manage-accounts").onclick = () => {
    message();
    panel.showModal();
    if (snapshot) renderAccounts(true);
    sync(true);
  };
  byId("routing").onsubmit = async e => {
    e.preventDefault();
    if (save.disabled) return;
    if (!byId("queue").hidden || state.remoteBusy) return message("รอให้คิวอัปโหลดเสร็จก่อน");
    save.disabled = saving = true;
    message();
    try {
      const roles = Object.fromEntries(snapshot.accounts.map(a => [a.id, effective(a)]));
      renderAccounts(false);
      await post("settings", { ...draft, roles });
      panel.close();
      await sync(true);
      await refresh();
      notice("บันทึกบัญชีและแชนแนลแล้ว");
    } catch (err) { message(err.message); }
    finally { saving = false; if (snapshot && panel.open) renderAccounts(false); }
  };

  const image = byId("login-qr"), text = byId("login-status"), form = byId("login-2fa");
  const retry = byId("retry-qr"), password = byId("login-password");
  const botForm = byId("login-bot"), botToken = byId("bot-token");
  let handle, attempt = 0, poll;
  let method = "start", prompt;
  function clear() {
    ++attempt;
    clearTimeout(poll);
    image.hidden = retry.hidden = form.hidden = botForm.hidden = true;
    botToken.value = "";
    image.removeAttribute("src");
    password.value = "";
    if (handle) post("login", { action: "cancel", token: handle }).catch(() => {});
    handle = "";
  }
  async function step(action, value) {
    const current = attempt;
    clearTimeout(poll);
    try {
      const pending = post("login", action === "bot" ? { action, botToken: value } : { action, token: handle, password: value });
      value = "";
      const result = await pending;
      if (current !== attempt || !login.open) {
        if (result.token) post("login", { action: "cancel", token: result.token }).catch(() => {});
        return;
      }
      if (result.token) handle = result.token;
      if (result.error) throw new Error(result.error);
      if (result.state === "done") {
        login.close();
        await sync(true, true);
        document.dispatchEvent(new Event("telegram-signed-in"));
        notice(method === "bot" ? "เพิ่ม Bot แล้ว กดตรวจ DC ข้างชื่อ Bot ได้เลย" : "เพิ่มบัญชีแล้ว เลือกบัญชีที่ต้องการใช้แล้วกดบันทึก");
        return;
      }
      image.hidden = result.state !== "qr";
      byId("qr-hint").hidden = method !== "start" || result.state === "password";
      if (result.image) image.src = "data:image/png;base64," + result.image;
      if (result.state === "password" || result.state === "code") {
        prompt = result.state;
        const code = prompt === "code";
        text.textContent = code ? "กรอกรหัสเข้าสู่ระบบที่ Telegram ส่งให้บัญชีของเบอร์ที่บันทึกไว้" : "ยืนยันรหัสผ่านสองขั้นตอนของบัญชีนี้";
        password.placeholder = code ? "รหัสยืนยัน Telegram" : "รหัสผ่าน 2FA ของ Telegram";
        password.setAttribute("aria-label", password.placeholder);
        password.inputMode = code ? "numeric" : "text";
        form.hidden = false;
        password.focus();
        return;
      }
      text.textContent = result.image ? "รอการสแกนจากมือถือ…" : "กำลังติดต่อ Telegram…";
      poll = setTimeout(() => step("poll"), 1100);
    } catch (err) {
      if (current !== attempt) return;
      clear();
      text.className = "error";
      text.textContent = err.message;
      if (method === "bot") {
        botForm.hidden = false;
        botToken.focus();
      } else retry.hidden = false;
    }
  }
  function begin(kind) {
    clear();
    method = kind;
    const bot = method === "bot";
    byId("sign-in-title").textContent = bot ? "เพิ่ม Bot ผ่าน MTProto" : "เพิ่มบัญชี Telegram";
    byId("auth-note").hidden = bot;
    byId("qr-hint").hidden = method !== "start";
    botForm.hidden = !bot;
    byId("bot-http-warning").hidden = window.isSecureContext;
    text.className = "";
    if (!login.open) login.showModal();
    if (bot) {
      text.textContent = "ใช้ API ID และ API Hash ที่ตั้งค่าไว้ใน Worker";
      botToken.focus();
      return;
    }
    text.textContent = method === "phone" ? "กำลังขอรหัสจาก Telegram…" : "กำลังขอ QR…";
    step(method);
  }
  botForm.onsubmit = event => {
    event.preventDefault();
    if (botForm.hidden || method !== "bot") return;
    const value = botToken.value.trim();
    botToken.value = "";
    if (!value) return botToken.focus();
    botForm.hidden = true;
    text.className = "";
    text.textContent = "กำลังตรวจสอบ Bot กับ Telegram…";
    step("bot", value);
  };
  byId("setup-bot").onclick = byId("add-bot").onclick = () => begin("bot");
  form.onsubmit = event => {
    event.preventDefault();
    form.hidden = true;
    step(prompt, password.value);
    password.value = "";
  };
  login.onclose = clear;
  byId("add-account").onclick = byId("setup-qr").onclick = () => begin("start");
  byId("setup-phone").onclick = byId("add-phone").onclick = () => begin("phone");
  retry.onclick = () => begin(method);
  if (state.mode) sync(true);
})();
