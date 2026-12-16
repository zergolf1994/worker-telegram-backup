"use strict";

const byId = id => document.getElementById(id);
const labels = { source: "ต้นฉบับ", processed: "ประมวลผลแล้ว" };
const states = { ready: "พร้อมกู้คืน", uploading: "กำลังอัปโหลด", deleting: "รอลบให้ครบ", incomplete: "อัปโหลดไม่ครบ" };
const state = { channel: "source", mode: "", files: [], partSize: 0 };
const dateFormat = new Intl.DateTimeFormat("th-TH", {
  day: "numeric", month: "short", year: "2-digit", hour: "2-digit", minute: "2-digit"
});
let activeUpload, stopQueue, toastTimer, refreshVersion = 0;
const busy = new Set();
const restores = new Map();
const restoreErrors = new Map();
const expanded = new Set();

function bytes(n) {
  const unit = n > 0 ? Math.min(4, Math.floor(Math.log10(n) / 3)) : 0;
  const value = (n / 1000 ** unit).toLocaleString("en-US", { maximumFractionDigits: 2 });
  return value + " " + ["B","KB","MB","GB","TB"][unit];
}

function node(tag, className, text) {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (text !== undefined) el.textContent = text;
  return el;
}

function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  const use = document.createElementNS(ns, "use");
  svg.setAttribute("class", "icon");
  svg.setAttribute("aria-hidden", "true");
  use.setAttribute("href", "#i-" + name);
  svg.append(use);
  return svg;
}

function button(label, symbol, className, onClick) {
  const b = node("button", className);
  if (symbol) b.append(icon(symbol));
  if (label) b.append(label);
  b.onclick = onClick;
  return b;
}

function warn(message = "") {
  byId("warning").textContent = message;
  byId("warning").hidden = !message;
}

function notice(message) {
  clearTimeout(toastTimer);
  byId("toast").hidden = false;
  byId("toast").textContent = message;
  toastTimer = setTimeout(() => byId("toast").hidden = true, 4000);
}

async function api(url, method = "GET", payload) {
  let res;
  const headers = method === "DELETE" && state.route ? { "X-Backup-Route": state.route } : {};
  if (payload) headers["Content-Type"] = "application/json";
  try { res = await fetch(url, { method, headers, body: payload ? JSON.stringify(payload) : undefined }); }
  catch { throw new Error("เชื่อมต่อไม่ได้ ตรวจว่า worker กำลังทำงานแล้วกดรีเฟรช"); }
  if (res.status === 204) return;
  const data = await res.json().catch(() => null);
  if (!res.ok || !data) throw new Error(data?.error || "คำขอไม่สำเร็จ ลองรีเฟรชอีกครั้ง");
  return data;
}

function saveLink(url, name) {
  const a = node("a");
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
}

function partName(f, i) {
  return f.name + "." + String(i + 1).padStart(3, "0");
}

function duration(seconds) {
  const s = Math.ceil(seconds);
  if (s < 60) return s + " วินาที";
  if (s < 3600) return Math.floor(s / 60) + " นาที " + s % 60 + " วินาที";
  return Math.floor(s / 3600) + " ชม. " + Math.floor(s % 3600 / 60) + " นาที";
}

function restorePanel(f, number, controller) {
  const total = number ? f.parts[number - 1].size : f.size;
  const start = performance.now();
  let last = start, done = 0, checking = true, finished = 0, firstRead = 0;
  const multiple = !number && f.parts.length > 1;
  const parts = node("div", "restore-parts" + (f.parts.length > 5 ? " many" : ""));
  const rows = [];
  const active = new Set();
  const panel = node("div", "restore");
  const info = node("div", "restore-info");
  const summary = node("div", "restore-summary");
  const stage = node("strong");
  const amount = node("span");
  const bar = node("progress");
  bar.max = total;
  bar.setAttribute("aria-label", "การกู้คืน " + f.name);
  const detail = node("p");
  const cancel = button("ยกเลิก", "close", "", () => controller.abort());
  cancel.setAttribute("aria-label", "ยกเลิกการกู้คืน " + f.name);
  summary.append(stage, amount);
  info.append(summary, bar, detail);
  panel.append(info, cancel);

  function addPart(index) {
    const row = node("div", "restore-part");
    const label = "." + String(index + 1).padStart(3, "0");
    const meter = node("progress");
    meter.max = f.parts[index].size;
    meter.value = 0;
    meter.setAttribute("aria-label", "การกู้คืนส่วน " + label);
    const amount = node("span", "part-amount", "0% · " + bytes(meter.max));
    const speed = node("span", "part-speed", "รอคิว");
    row.append(node("b", "", label), meter, amount, speed);
    parts.append(row);
    rows.push({ row, meter, amount, speed });
  }

  function updatePart(part, now) {
    if (checking) {
      checking = false;
      firstRead = last = now;
      if (multiple) panel.append(parts);
    }
    const complete = part.done === part.total;
    if (complete) finished++;
    if (!multiple) return;
    // Reads can start out of order. Keep the rows in their original order.
    while (rows.length < part.number) addPart(rows.length);
    const item = rows[part.number - 1];
    item.last = now;
    item.meter.value = part.done;
    item.amount.textContent = Math.floor(part.done / part.total * 100) + "% · " +
      bytes(part.done) + " / " + bytes(part.total);
    item.speed.textContent = part.bytesPerSecond > 0 ? bytes(part.bytesPerSecond) + "/s" : "กำลังเริ่ม…";
    item.speed.title = "ความเร็วเฉลี่ยของส่วนนี้";
    item.row.classList.remove("stalled");
    if (complete) {
      item.row.classList.add("received");
      item.speed.prepend(icon("check"));
      active.delete(item);
    } else active.add(item);
  }

  function paint() {
    const now = performance.now();
    const elapsed = (now - (firstRead || start)) / 1000;
    const idle = (now - last) / 1000;
    const from = state.mode === "telegram" ? "Telegram" : "เครื่องนี้";
    const target = number ? "ส่วนที่ " + number : "ไฟล์ " + f.parts.length + " ส่วน";
    if (checking) stage.textContent = "กำลังตรวจสอบ" + target + " ใน " + from + "…";
    else if (done === total) stage.textContent = "กำลังตรวจสอบ SHA-256…";
    else stage.textContent = "กำลังรับข้อมูลจาก " + from + (multiple ?
      " · ครบ " + finished + "/" + f.parts.length + " ส่วน" : number ? " · ส่วนที่ " + number : "");
    for (const item of active) {
      if (now - item.last >= 10000) {
        item.row.classList.add("stalled");
        item.speed.textContent = "รอข้อมูล " + Math.floor((now - item.last) / 1000) + " วินาที";
      }
    }
    bar.value = done;
    amount.textContent = Math.floor(done / total * 100) + "% · " + bytes(done) + " จาก " + bytes(total);
    detail.classList.toggle("stalled", idle >= 10 && done < total);
    if (done === total) detail.textContent = "รับข้อมูลครบแล้ว รอผลตรวจไฟล์ก่อนบันทึก";
    else if (idle >= 10) detail.textContent = "ยังไม่มีข้อมูลเพิ่ม " + Math.floor(idle) + " วินาที · กำลังรอการตอบกลับ";
    else if (checking) detail.textContent = "ตรวจว่ามีไฟล์อยู่และขนาดตรงกับรายการสำรองก่อนดาวน์โหลด";
    else if (done && elapsed >= 1) {
      const rate = done / elapsed;
      detail.textContent = (multiple ? "ความเร็วรวมเฉลี่ย " : "เฉลี่ย ") + bytes(rate) + "/s · เหลือประมาณ " + duration((total - done) / rate);
    } else detail.textContent = "กำลังประเมินความเร็ว…";
  }
  paint();
  const timer = setInterval(paint, 1000);
  return {
    panel,
    update(event) {
      const now = performance.now();
      if (event.done > done) last = now;
      done = event.done;
      if (event.part) updatePart(event.part, now);
      paint();
    },
    stop() { clearInterval(timer); }
  };
}

// A network chunk can split a JSON event or contain several events.
async function* eventsFrom(url, signal, options = {}) {
  const res = await fetch(url, { method: "POST", signal, ...options });
  if (!res.ok) {
    const result = await res.json().catch(() => null);
    throw new Error(result?.error || "เริ่มโอนไฟล์ไม่ได้");
  }
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buffer = "";
  while (true) {
    const chunk = await reader.read();
    if (chunk.done) break;
    buffer += chunk.value;
    const lines = buffer.split("\n");
    buffer = lines.pop();
    for (const line of lines) {
      const event = JSON.parse(line);
      if (event.error) throw new Error(event.error);
      yield event;
    }
  }
}

async function prepareDownload(id, number, signal, progress) {
  for await (const event of eventsFrom("/api/files/" + id + "/prepare?progress=1&part=" + number, signal)) {
    if (event.url) return event.url;
    progress.update(event);
  }
  throw new Error("ขาดการเชื่อมต่อก่อนตรวจไฟล์เสร็จ ลองดาวน์โหลดอีกครั้ง");
}

async function download(f, number = 0) {
  if (busy.has(f.id)) return;
  const controller = new AbortController();
  const progress = restorePanel(f, number, controller);
  restoreErrors.delete(f.id);
  restores.set(f.id, progress.panel);
  busy.add(f.id);
  warn();
  render();
  try {
    const url = await prepareDownload(f.id, number, controller.signal, progress);
    controller.signal.throwIfAborted();
    saveLink(url, number ? partName(f, number - 1) : f.name);
    notice("ตรวจ SHA-256 ผ่านแล้ว เริ่มดาวน์โหลด");
  } catch (err) {
    if (controller.signal.aborted) notice("ยกเลิกการกู้คืนแล้ว");
    else {
      const message = err instanceof TypeError ? "การเชื่อมต่อขาดหาย ตรวจสอบ Worker แล้วลองใหม่" : err.message;
      restoreErrors.set(f.id, message);
      if (!progress.panel.isConnected) warn(f.name + " — " + message);
    }
  } finally {
    progress.stop();
    restores.delete(f.id);
    busy.delete(f.id);
    render();
  }
}

function askDelete(f) {
  const dialog = byId("delete-dialog");
  byId("delete-name").textContent = f.name;
  const place = state.mode === "local" ? "ที่เก็บจำลองในเครื่อง" : "แชนแนล Telegram";
  byId("delete-info").textContent = "จะลบข้อมูลสำรอง " + f.parts.length +
    " ส่วนและรายการกำกับจาก" + place + " การลบนี้ย้อนกลับไม่ได้ ไฟล์ที่เลือกจากเครื่องตอนอัปโหลดยังอยู่";
  byId("confirm").onclick = async () => {
    dialog.close();
    warn();
    busy.add(f.id);
    render();
    try {
      await api("/api/files/" + f.id, "DELETE");
      restoreErrors.delete(f.id);
      expanded.delete(f.id);
      notice("ลบไฟล์สำรองแล้ว");
    } catch (err) { warn(err.message); }
    finally {
      busy.delete(f.id);
      await refresh();
    }
  };
  dialog.showModal();
}

const playerDialog = byId("player-dialog");
const player = byId("player");
const playback = byId("player-state");
const partInput = byId("part-mb");

const copyDialog = byId("copy-dialog");
const manualURL = byId("manual-url");
const playerCopy = byId("player-copy");
let copyTimer;
manualURL.onclick = () => manualURL.select();
copyDialog.onclose = () => { manualURL.value = ""; };

function localStream(f) {
  return new URL("/api/files/" + f.id + "/stream", location.origin).href;
}

async function copyStream(f, trigger) {
  const url = localStream(f);
  trigger.disabled = true;
  try {
    await navigator.clipboard.writeText(url);
    if (trigger === playerCopy) {
      clearTimeout(copyTimer);
      byId("player-copy-label").textContent = "คัดลอกแล้ว";
      copyTimer = setTimeout(() => {
        byId("player-copy-label").textContent = "คัดลอก URL";
      }, 2500);
    } else {
      notice("คัดลอก URL สตรีมแล้ว · ใช้ได้ขณะ Worker ทำงาน");
    }
  } catch {
    manualURL.value = url;
    copyDialog.showModal();
    manualURL.focus();
    manualURL.select();
  } finally {
    trigger.disabled = false;
  }
}

function showPlayer(f, isVideo) {
  clearTimeout(copyTimer);
  byId("player-copy-label").textContent = "คัดลอก URL";
  playerCopy.onclick = () => copyStream(f, playerCopy);
  byId("media-name").textContent = f.name;
  byId("media-info").textContent = [state.mode === "local" ? "ในเครื่อง" : "Telegram",
    labels[f.channel], bytes(f.size), f.parts.length + " ส่วน"].join(" · ");
  playback.classList.remove("error");
  playback.textContent = "กำลังเปิดไฟล์…";
  player.classList.toggle("audio-only", !isVideo);
  player.setAttribute("aria-label", f.name);
  byId("player-download").onclick = () => {
    playerDialog.close();
    download(f);
  };
  playerDialog.showModal();
  player.src = localStream(f);
  player.play().catch(err => {
    if (err.name === "NotAllowedError") playback.textContent = "กดเล่นเพื่อเริ่ม";
  });
}

for (const [event, message] of Object.entries({
  playing: "กำลังเล่น", waiting: "กำลังโหลด…", seeking: "กำลังเลื่อนไปยังตำแหน่งที่เลือก…",
  pause: "หยุดชั่วคราว", ended: "เล่นจบแล้ว", loadedmetadata: "พร้อมเล่น"
})) {
  player.addEventListener(event, () => {
    if (playerDialog.open && !player.error) playback.textContent = message;
  });
}
player.onerror = () => {
  if (!playerDialog.open || !player.hasAttribute("src")) return;
  playback.classList.add("error");
  playback.textContent = player.error?.code === 2
    ? "โหลดข้อมูลไม่สำเร็จ ตรวจการเชื่อมต่อแล้วลองอีกครั้ง"
    : "เล่นไม่ได้ในเบราว์เซอร์นี้ ลองดาวน์โหลดแล้วเปิดด้วยเครื่องเล่นในเครื่อง";
};
playerDialog.onclose = () => {
  player.pause();
  player.removeAttribute("src");
  player.load();
};

// These are approximate site labels, never a substitute for Telegram's DC IDs.
const dcPlaces = new Map([
  [1, "ไมอามี · สหรัฐฯ"], [2, "อัมสเตอร์ดัม · เนเธอร์แลนด์"],
  [3, "ไมอามี · สหรัฐฯ"], [4, "อัมสเตอร์ดัม · เนเธอร์แลนด์"], [5, "สิงคโปร์"]
]);
const checkingDC = new Set();
const dcErrors = new Map();

function dcName(id) {
  if (!(id > 0)) return "ไม่พบข้อมูล DC";
  return "DC" + id + " · " + (dcPlaces.get(id) || "ไม่ทราบตำแหน่ง");
}

function dcLabel() {
  byId("mode-label").textContent = state.mode === "local" ? "โหมดทดลอง" :
    state.currentDC > 0 ? "Telegram · DC" + state.currentDC : "Telegram";
}

let dcSubject, dcRequest = 0;
async function inspectNetwork() {
  const account = dcSubject, serial = ++dcRequest;
  const retry = byId("dc-refresh");
  const status = byId("dc-status");
  retry.disabled = true;
  status.classList.remove("error");
  status.textContent = "กำลังตรวจสอบ…";
  const current = account ? account.dc : state.currentDC;
  byId("dc-current").textContent = current ? dcName(current) : "—";
  for (const field of ["nearest", "country"]) byId("dc-" + field).parentElement.hidden = !!account?.bot;
  for (const field of ["nearest", "country", "elapsed"]) byId("dc-" + field).textContent = "—";
  try {
    const info = account ? await api("/api/accounts/dc", "POST", { id: account.id }) : await api("/api/dc", "POST");
    if (serial !== dcRequest) return;
    if (!account || account.id === state.mainAccount) {
      state.currentDC = info.current;
      dcLabel();
    }
    for (const field of ["nearest", "country"]) byId("dc-" + field).parentElement.hidden = !info.nearest;
    byId("dc-current").textContent = dcName(info.current);
    byId("dc-nearest").textContent = dcName(info.nearest);
    byId("dc-country").textContent = info.country || "—";
    byId("dc-elapsed").textContent = info.elapsedMs + " ms";
    status.textContent = "ตรวจเมื่อ " + dateFormat.format(new Date(info.checkedAt));
  } catch (err) {
    if (serial !== dcRequest) return;
    status.classList.add("error");
    status.textContent = err.message;
  } finally { if (serial === dcRequest) retry.disabled = false; }
}

function showAccountDC(account) {
  dcSubject = account;
  const subject = byId("dc-subject");
  subject.hidden = !account;
  subject.textContent = account ? (account.bot ? "Bot · " : "บัญชี · ") + account.name : "";
  const enabled = state.mode === "telegram";
  byId("dc-local").hidden = enabled;
  byId("dc-network").hidden = !enabled;
  byId("dc-dialog").showModal();
  if (enabled) inspectNetwork();
}
byId("dc-open").onclick = () => showAccountDC(null);
byId("dc-refresh").onclick = inspectNetwork;

function dcParts(f) {
  const known = f.parts.filter(p => p.dcId > 0);
  const ids = Array.from(new Set(known.map(p => p.dcId))).sort((a,b) => a-b);
  return {ids, unknown:f.parts.length - known.length};
}

function uploadDCLabel(dc, mediaOnly) {
  return mediaOnly ? "Media-only DC4" : dc ? "DC" + dc : "Auto";
}

function storageDCLabel(ids, unknown) {
  if (!ids?.length) return "ยังไม่ทราบ DC";
  return "เก็บที่ " + ids.map(id => "DC" + id).join(" / ") + (unknown ? " · ไม่ครบ" : "");
}

async function checkFileDC(f) {
  if (checkingDC.has(f.id)) return;
  checkingDC.add(f.id);
  dcErrors.delete(f.id);
  expanded.add(f.id);
  render();
  try {
    const updated = await api("/api/files/" + f.id + "/dc", "POST");
    const idx = state.files.findIndex(file => file.id === f.id);
    if (idx !== -1) state.files[idx] = updated;
  } catch (err) {
    dcErrors.set(f.id, err.message);
  } finally {
    checkingDC.delete(f.id);
    render();
  }
}

function addFileDC(f, meta, more, details) {
  const {ids, unknown} = dcParts(f);
  const loading = checkingDC.has(f.id);
  const mismatch = f.uploadDC > 0 && ids.some(id => id !== f.uploadDC);
  const route = f.uploadDC ? "เลือก " + uploadDCLabel(f.uploadDC, f.uploadMediaOnly) + " → " : "";
  const label = route + (ids.length ? storageDCLabel(ids, unknown) : "ตรวจ DC");
  const tag = button(loading ? "กำลังตรวจ…" : label, null, "dc-file", () => {
    if (!ids.length) checkFileDC(f);
    else details.click();
  });
  tag.classList.toggle("mismatch", mismatch);
  tag.title = mismatch ? "Telegram รายงาน DC ต่างจากที่เลือก" : "ดู DC ของไฟล์และแต่ละส่วน";
  tag.setAttribute("aria-label", f.name + " · " + label);
  tag.disabled = loading;
  meta.append(tag);
  const summary = node("div", "dc-summary");
  const text = node("div");
  const location = ids.length ? ids.map(dcName).join(" / ") : f.dcCheckedAt ? "ไม่พบข้อมูล DC" : "ยังไม่ได้ตรวจ DC";
  const target = f.uploadDC ? "เลือก " + uploadDCLabel(f.uploadDC, f.uploadMediaOnly) : "อัปโหลดอัตโนมัติ";
  text.append(node("b", mismatch ? "mismatch" : "", target + " → " + (ids.length ? "Telegram รายงาน " : "") + location));
  let note = "อ่านเฉพาะข้อมูลข้อความใน Telegram";
  if (ids.length || f.dcCheckedAt) {
    note = ids.length ? "ตำแหน่งโดยประมาณ" : "ตรวจสอบว่าเอกสารยังอยู่และคำบรรยายตรงกับต้นฉบับ";
    if (unknown) note += " · ไม่ทราบ DC " + unknown + " ส่วน";
    note += f.dcCheckedAt ? " · ตรวจเมื่อ " + dateFormat.format(new Date(f.dcCheckedAt)) : " · ข้อมูลขณะอัปโหลด";
  }
  text.append(node("small", "", note));
  const check = button(loading ? "กำลังตรวจ…" : "ตรวจ DC จาก Telegram", "refresh", "", () => checkFileDC(f));
  check.disabled = loading;
  summary.append(text, check);
  more.append(summary);
  if (dcErrors.has(f.id)) more.append(node("p", "dc-problem", dcErrors.get(f.id)));
}

function fileRow(f) {
  const article = node("article", "entry");
  const row = node("div", "grid");
  const file = node("div", "file");
  const info = node("div");
  const working = busy.has(f.id);
  const restore = restores.get(f.id);
  const problem = !working && restoreErrors.get(f.id);
  const status = node("span", "status " + f.state, restore ? "กำลังกู้คืน" : working ? "กำลังลบ…" : states[f.state]);
  if (problem) {
    status.className = "status error";
    status.textContent = "กู้คืนไม่สำเร็จ";
  } else if (f.state === "ready" && !working) status.prepend(icon("check"));
  const meta = node("div", "file-meta");
  meta.append(status);
  info.append(node("bdi", "filename", f.name), meta);
  const isVideo = /\.(mp4|mkv|avi|mov|webm|m4v)$/i.test(f.name);
  file.append(icon(isVideo ? "processed" : "file"), info);

  const more = node("div", "more");
  more.hidden = !expanded.has(f.id);
  const details = button(f.parts.length + " ส่วน", null, "details quiet", () => {
    more.hidden = !more.hidden;
    if (more.hidden) expanded.delete(f.id);
    else expanded.add(f.id);
    details.setAttribute("aria-expanded", String(!more.hidden));
  });
  details.append(icon("chevron"));
  details.setAttribute("aria-expanded", String(!more.hidden));
  details.title = "ดูรายละเอียดและดาวน์โหลดแยกส่วน";
  const time = node("time", "", dateFormat.format(new Date(f.created)));
  time.dateTime = f.created;

  const actions = node("div", "file-actions");
  if (f.state === "ready") {
    if (isVideo || /\.(mp3|m4a|aac|wav|ogg|opus|flac)$/i.test(f.name)) {
      const play = button("เล่น", "play", "play", () => showPlayer(f, isVideo));
      play.setAttribute("aria-label", "เล่น " + f.name);
      play.disabled = working || state.pool?.stream === 0;
      const copy = button("คัดลอก URL", "link", "copy-link", () => copyStream(f, copy));
      copy.title = "คัดลอก URL สตรีม";
      copy.setAttribute("aria-label", "คัดลอก URL สตรีม " + f.name);
      actions.append(play, copy);
    }
    const label = f.parts.length > 1 ? "รวมและโหลด" : "ดาวน์โหลด";
    const get = button(working ? "กำลังทำงาน" : label, "download", "download", () => download(f));
    get.title = label;
    get.setAttribute("aria-label", label + " " + f.name);
    get.disabled = working || state.pool?.download === 0;
    actions.append(get);
  }
  const remove = button("", "remove", "square quiet remove", () => askDelete(f));
  remove.disabled = working || f.state === "uploading" || state.pool?.delete === 0;
  remove.title = f.state === "deleting" ? "ลองลบอีกครั้ง" : "ลบไฟล์";
  remove.setAttribute("aria-label", remove.title + " " + f.name);
  actions.append(remove);
  row.append(file, node("span", "", bytes(f.size)), details, time, actions);

  if (state.mode === "telegram") {
    const sender = f.uploaderId ? (f.uploaderName || "Telegram") + " · " + f.uploaderId : "ไม่มีข้อมูลผู้ส่ง";
    more.append(node("p", "file-sender", "อัปโหลดโดย " + sender));
  }
  if (f.sha256) {
    const digest = node("p", "", "SHA-256  ");
    digest.append(node("code", "", f.sha256));
    more.append(digest);
  } else {
    more.append(node("p", "", "รายการยังไม่สมบูรณ์ หากการอัปโหลดหยุดลง ให้ลบรายการนี้แล้วอัปโหลดใหม่"));
  }
  const showDC = state.mode === "telegram" && f.state === "ready";
  if (showDC) addFileDC(f, meta, more, details);
  if (f.state === "ready") {
    const test = button("ทดสอบความเร็ว", "speed", "benchmark", () => openBenchmark(f));
    test.disabled = working || state.pool?.download === 0;
    test.setAttribute("aria-label", "ทดสอบความเร็ว " + f.name);
    meta.append(test);
  }
  if (f.parts.length > 1 && f.state === "ready") {
    f.parts.forEach((p, i) => {
      const part = node("div", "row");
      const get = button("ดาวน์โหลดส่วนที่ " + (i + 1), "download", "", () => download(f, i + 1));
      get.disabled = working || state.pool?.download === 0;
      const desc = node("span", "", partName(f, i) + " · " + bytes(p.size));
      if (showDC) desc.append(node("span", "dc-part", p.dcId ? dcName(p.dcId) :
        f.dcCheckedAt ? "ไม่พบข้อมูล DC" : "ยังไม่ได้ตรวจ DC"));
      part.append(desc, get);
      more.append(part);
    });
  }
  article.append(row);
  if (restore) article.append(restore);
  if (problem) {
    const alert = node("p", "error restore-error", problem);
    alert.setAttribute("role", "alert");
    article.append(alert);
  }
  article.append(more);
  return article;
}

function render() {
  const local = state.mode === "local";
  if (state.mode) {
    dcLabel();
    byId("mode").className = "mode " + state.mode;
    byId("mode-info").textContent = local
      ? "ข้อมูลอยู่ในเครื่องเท่านั้น หากต้องการใช้ Telegram ให้เปลี่ยน BACKUP_MODE เป็น telegram แล้วเปิด Worker ใหม่เพื่อตั้งค่าผ่านหน้าเว็บ"
      : state.sharedChannel
        ? "ไฟล์ต้นฉบับและไฟล์ที่ประมวลผลแล้วเก็บในแชนแนลส่วนตัวเดียวกัน แยกหมวดบนหน้าเว็บ"
        : "เลือก Storage ในหน้าจัดการบัญชี";
    byId("destination").textContent = local
      ? "โหมดทดลองเก็บไฟล์ในเครื่องเท่านั้น ยังไม่ส่งไป Telegram"
      : !state.route ? "ยังไม่ได้เลือกแชนแนล · หมวด" + labels[state.channel]
      : "Telegram · สุ่มบัญชีที่พร้อมตามงาน" +
        " · หมวด" + labels[state.channel];
    if (!partInput.dataset.initialized) {
      const mb = state.partSize / 1000000;
      if (Number.isInteger(mb) && mb >= 1 && mb <= 1900) {
        partInput.value = mb;
        partInput.required = true;
      } else {
        partInput.placeholder = "เดิม";
      }
      partInput.dataset.initialized = "true";
    }
    byId("split-info").textContent = partInput.required
      ? "เลือกได้หลายไฟล์ · กำหนดขนาดต่อส่วนได้ 1–1,900 MB"
      : "เว้นว่างเพื่อใช้ค่าเดิม " + (state.partSize / 1048576) + " MiB";
  }
  byId("drop-title").textContent = state.channel === "source"
    ? "ลากไฟล์ต้นฉบับมาวางที่นี่" : "ลากไฟล์ที่ประมวลผลแล้วมาวางที่นี่";
  document.querySelectorAll("[data-channel]").forEach(tab => {
    const k = tab.dataset.channel;
    tab.setAttribute("aria-pressed", String(k === state.channel));
    byId(k + "-count").textContent = state.files.filter(f => f.channel === k).length;
  });
  const query = byId("search").value.trim().toLowerCase();
  const shown = state.files.filter(f => f.channel === state.channel && f.name.toLowerCase().includes(query));
  byId("total").textContent = shown.length + " ไฟล์ · " + bytes(shown.reduce((n, f) => n + f.size, 0));
  byId("list").replaceChildren(...shown.map(fileRow));
  byId("empty").hidden = !state.mode || shown.length > 0;
  byId("empty-title").textContent = query ? "ไม่พบชื่อไฟล์ที่ค้นหา" : "ยังไม่มีไฟล์สำรอง";
  byId("empty-hint").textContent = query ? "ลองใช้คำค้นอื่นหรือสลับหมวด" : "ไฟล์ที่อัปโหลดในหมวดนี้จะแสดงที่นี่";
}

async function refresh() {
  const version = ++refreshVersion;
  byId("refresh").disabled = true;
  try {
    const data = await api("/api/files");
    if (version !== refreshVersion) return;
    Object.assign(state, data);
    updateUploadControls();
    document.dispatchEvent(new Event("files-loaded"));
    render();
  } catch (err) {
    warn(err.message);
  } finally {
    if (version === refreshVersion) byId("refresh").disabled = false;
  }
}

// A server can reject an upload before the browser finishes writing its body.
// Recover the original result without sending the file a second time.
async function recoverUpload(id, route) {
  const headers = { "X-Upload-ID": id };
  if (route) headers["X-Backup-Route"] = route;
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 5000);
  let result;
  try {
    const res = await fetch("/api/files/upload-result", { headers, signal: controller.signal });
    if (res.ok) result = await res.json();
  } catch {
    // The Worker itself may be unreachable. Do not assume the upload failed.
  } finally {
    clearTimeout(timeout);
  }
  if (result?.state === "done") return;
  throw new Error(result?.error || "การเชื่อมต่อขาดหาย ยังยืนยันผลไม่ได้ กรุณาตรวจรายการก่อนอัปโหลดซ้ำ");
}

function uploadOne(file, channel, partSizeMB, route) {
  return new Promise((resolve, reject) => {
    if (!file.size) return reject(new Error("ไฟล์ว่าง"));
    const xhr = activeUpload = new XMLHttpRequest();
    const query = new URLSearchParams({ name: file.name, channel });
    if (partSizeMB) query.set("partSizeMB", partSizeMB);
    xhr.open("POST", "/api/files?" + query);
    const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, "0")).join("");
    xhr.setRequestHeader("X-Upload-ID", id);
    if (route) xhr.setRequestHeader("X-Backup-Route", route);
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.responseType = "json";
    xhr.upload.onprogress = e => {
      const percent = Math.floor(e.loaded / file.size * 100);
      byId("progress").value = percent;
      byId("percent").textContent = percent >= 100 ? "กำลังบันทึกและตรวจสอบรายการ…" :
        percent + "% · " + bytes(e.loaded) + " จาก " + bytes(file.size);
    };
    xhr.onload = () => xhr.status === 201 ? resolve() :
      reject(new Error(xhr.response?.error || "อัปโหลดไม่สำเร็จ"));
    xhr.onerror = () => {
      byId("percent").textContent = "กำลังตรวจผลจาก Worker…";
      recoverUpload(id, route).then(resolve, reject);
    };
    xhr.onabort = () => reject(new Error("ยกเลิกการอัปโหลดแล้ว"));
    xhr.send(file);
  });
}

function updateUploadControls() {
  const sending = !byId("queue").hidden;
  const disabled = sending || !state.mode || (state.mode === "telegram" && !state.canWrite);
  byId("pick").disabled = disabled;
  partInput.disabled = sending;
  byId("upload-dc-control").hidden = state.mode !== "telegram";
  byId("upload-dc-control").disabled = sending || !!state.remoteSubmitting;
  const dc = state.mode === "telegram" ? state.uploadDC : 0, note = byId("upload-dc-note");
  byId("upload-dc-label").textContent = "DC อัปโหลด · " + uploadDCLabel(dc, state.uploadMediaOnly);
  const ready = state.uploadDCs || [];
  note.hidden = !dc;
  const mismatch = dc && ready.length && ready.every(n => n > 0 && n !== dc);
  note.classList.toggle("access-issue", !!mismatch);
  if (mismatch) {
    const list = [...new Set(ready)].sort().map(n => "DC" + n).join(" / ");
    note.textContent = "บัญชีที่พร้อมอัปโหลดอยู่ " + list + " · Telegram อาจปฏิเสธการส่งไป DC" + dc + " โดยระบบจะไม่สลับ DC เอง";
  } else if (dc) {
    note.textContent = "เลือกบัญชีที่เชื่อมต่อ DC" + dc + " ก่อนถ้ามี · ตรวจ DC ที่ Telegram รายงานได้ใต้ชื่อไฟล์";
  }
  byId("remote-submit").disabled = disabled || !!state.remoteSubmitting;
  byId("remote-url").disabled = sending || !!state.remoteSubmitting;
}

async function enqueue(files) {
  if (!files.length || !state.mode) return;
  if (state.mode === "telegram" && !state.canWrite) return notice("ตรวจบัญชีอัปโหลดและแชนแนลก่อนส่งไฟล์");
  const route = state.route;
  if (!byId("queue").hidden) return notice("รอคิวปัจจุบันเสร็จก่อนเพิ่มไฟล์");
  if (!validSize()) return;
  const partSizeMB = partInput.value ? String(partInput.valueAsNumber) : "";
  const uploadDC = state.uploadDC, mediaOnly = state.uploadMediaOnly;
  const channel = state.channel;
  const errors = [];
  let done = 0;
  stopQueue = false;
  byId("queue").hidden = false;
  updateUploadControls();
  warn();
  for (const [i, file] of files.entries()) {
    if (stopQueue) break;
    if (state.route !== route || state.uploadDC !== uploadDC || state.uploadMediaOnly !== mediaOnly) {
      errors.push("หยุดคิวเพราะบัญชี แชนแนล หรือ DC อัปโหลดเปลี่ยนไป");
      break;
    }
    byId("progress").value = 0;
    byId("current").textContent = labels[channel] + (uploadDC ? " · " + uploadDCLabel(uploadDC, mediaOnly) : "") + " · " + (i + 1) + "/" + files.length + "  " + file.name;
    byId("percent").textContent = "กำลังเริ่มอัปโหลด…";
    try {
      await uploadOne(file, channel, partSizeMB, route);
      done++;
    } catch (err) { errors.push(file.name + " — " + err.message); }
    activeUpload = null;
    await refresh();
  }
  byId("queue").hidden = true;
  updateUploadControls();
  if (errors.length) warn(errors.join("\n"));
  if (done) notice("บันทึกไฟล์" + labels[channel] + "แล้ว " + done + " ไฟล์");
}

byId("refresh").onclick = () => { warn(); refresh(); };
byId("mode").onclick = () => byId("mode-dialog").showModal();
byId("search").oninput = render;
function validSize() {
  if (partInput.reportValidity()) return true;
  warn("ขนาดต่อส่วนต้องเป็นจำนวนเต็ม 1–1,900 MB");
  return false;
}
byId("pick").onclick = () => { if (validSize()) byId("picker").click(); };
byId("picker").onchange = e => {
  enqueue(Array.from(e.target.files));
  e.target.value = "";
};
byId("cancel").onclick = () => { stopQueue = true; activeUpload?.abort(); };
document.querySelectorAll("[data-channel]").forEach(tab => tab.onclick = () => {
  state.channel = tab.dataset.channel;
  byId("search").value = "";
  render();
});
const drop = byId("drop");
drop.ondragover = event => { event.preventDefault(); drop.classList.add("drag"); };
drop.ondragleave = event => { if (!drop.contains(event.relatedTarget)) drop.classList.remove("drag"); };
drop.ondrop = event => {
  event.preventDefault();
  drop.classList.remove("drag");
  enqueue(Array.from(event.dataTransfer.files));
};
for (const event of ["dragover","drop"]) {
  window.addEventListener(event, e => e.preventDefault());
}

function orderPieces(files) {
  if (files.length < 2) throw new Error("เลือกอย่างน้อย 2 ส่วนพร้อมกัน");
  const pieces = files.map(file => {
    const match = /^(.+)\.(?:part)?(\d{3,})$/i.exec(file.name);
    if (!match || !file.size) throw new Error("ต้องเป็นส่วนไฟล์ที่มีข้อมูลและลงท้ายด้วย .001, .002 หรือ .part001");
    return { file, name: match[1], n: Number(match[2]) };
  }).sort((a,b) => a.n - b.n);
  const name = pieces[0].name;
  if (pieces.some(p => p.name !== name)) throw new Error("กรุณาเลือกส่วนของไฟล์เดียวกัน");
  if (pieces.some((p,i) => p.n !== i + 1)) throw new Error("หมายเลขส่วนซ้ำหรือขาดหาย ต้องเรียงตั้งแต่ 001");
  return { name, files: pieces.map(p => p.file), size: pieces.reduce((sum,p) => sum + p.file.size, 0) };
}

let mergePlan;
const mergeDialog = byId("merge-dialog");
const combine = byId("combine");
const mergeError = byId("merge-error");
function resetMerge() {
  mergePlan = null;
  byId("pieces").value = "";
  byId("merge-summary").textContent = "";
  combine.disabled = true;
  mergeError.hidden = true;
}
byId("merge").onclick = () => { resetMerge(); mergeDialog.showModal(); };
document.querySelectorAll("[data-close]").forEach(b => b.onclick = () => b.closest("dialog").close());
mergeDialog.onclose = resetMerge;
byId("select-pieces").onclick = () => byId("pieces").click();
byId("pieces").onchange = event => {
  const files = Array.from(event.target.files);
  resetMerge();
  try {
    mergePlan = orderPieces(files);
    byId("merge-summary").textContent = mergePlan.name + " · " + files.length + " ส่วน · " + bytes(mergePlan.size);
    combine.disabled = false;
  } catch (err) {
    mergeError.textContent = err.message;
    mergeError.hidden = false;
  }
};

async function saveCombined(plan) {
  if (!window.showSaveFilePicker) {
    const url = URL.createObjectURL(new Blob(plan.files, { type:"application/octet-stream" }));
    saveLink(url, plan.name);
    setTimeout(() => URL.revokeObjectURL(url), 60000);
    return;
  }
  const handle = await window.showSaveFilePicker({ suggestedName: plan.name });
  const output = await handle.createWritable();
  try {
    for (const file of plan.files) {
      await file.stream().pipeTo(output, { preventClose:true });
    }
    await output.close();
  } catch (err) {
    await output.abort().catch(() => {});
    throw err;
  }
}

combine.onclick = async () => {
  const plan = mergePlan;
  const buttons = mergeDialog.querySelectorAll("button");
  buttons.forEach(b => b.disabled = true);
  mergeDialog.oncancel = e => e.preventDefault();
  combine.textContent = "กำลังรวมไฟล์…";
  mergeError.hidden = true;
  try {
    await saveCombined(plan);
    mergeDialog.close();
    notice("รวมไฟล์แล้ว " + plan.name);
  } catch (err) {
    if (err.name !== "AbortError") {
      mergeError.hidden = false;
      mergeError.textContent = "รวมไฟล์ไม่ได้ ตรวจสอบพื้นที่ว่างและสิทธิ์บันทึก แล้วลองอีกครั้ง";
    }
  } finally {
    mergeDialog.oncancel = null;
    buttons.forEach(b => b.disabled = false);
    combine.textContent = "รวมและบันทึก";
  }
};

// worker.js starts the dashboard only after setup.
