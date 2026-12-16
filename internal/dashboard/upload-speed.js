"use strict";

(() => {
  const open = byId("speed-open"), dialog = byId("speed-dialog"), close = byId("speed-close");
  const size = byId("speed-size"), file = byId("speed-file"), budget = byId("speed-budget");
  const start = byId("speed-start"), cancel = byId("speed-cancel"), apply = byId("speed-apply");
  const status = byId("speed-status"), progress = byId("speed-progress"), target = byId("speed-target");
  const profiles = [3, 8, 16, 24], rows = new Map();
  let controller, best, active;
  const custom = () => size.value === "file";
  const fileSize = () => custom() ? file.files[0]?.size || 0 : Number(size.value) * 1e6;
  const label = i => "ABCD"[i];

  function reset() {
    best = active = null;
    target.textContent = "Worker → Telegram · " + uploadDCLabel(state.uploadDC, state.uploadMediaOnly) + " · ใช้บัญชีเดียวทั้ง 4 รอบ";
    file.hidden = !custom();
    apply.hidden = progress.hidden = true;
    progress.value = 0;
    start.textContent = "เริ่มทดสอบ 4 แบบ";
    const length = fileSize();
    start.disabled = length < 16e6 || length > 500e6;
    budget.textContent = start.disabled ? "เลือกไฟล์ที่มีขนาด 16–500 MB" :
      "ส่งไป Telegram รวม " + bytes(length * 4) + " · ใช้พื้นที่ชั่วคราว " + bytes(length) +
      (custom() ? " · ส่งจากเครื่องไป Worker ครั้งเดียว" : "");
    status.className = "";
    status.textContent = "จับเวลาเฉพาะช่วง Worker ส่งไป Telegram รวมเวลาเชื่อมต่อแต่ละรอบ";
    const body = byId("speed-rows");
    body.replaceChildren();
    profiles.forEach((n, i) => {
      const row = node("tr");
      for (const text of [label(i), n, n, "—", "—"]) row.append(node("td", "", text));
      rows.set(n, row);
      body.append(row);
    });
  }

  document.addEventListener("files-loaded", () => { open.hidden = state.mode !== "telegram"; });
  open.onclick = () => {
    if (!state.canWrite) return notice("กรุณาเปิดสิทธิ์อัปโหลดให้บัญชีที่เข้าถึง Storage ได้");
    if (!byId("queue").hidden || state.remoteBusy || state.remoteSubmitting) return notice("รอให้คิวอัปโหลดเสร็จก่อนทดสอบ");
    if (!rows.size || !best) reset();
    dialog.showModal();
  };
  size.onchange = file.onchange = reset;
  function busyUI(on) {
    close.disabled = size.disabled = file.disabled = on;
    start.hidden = on;
    cancel.hidden = !on;
  }
  cancel.onclick = () => controller?.abort();
  dialog.oncancel = e => {
    if (controller) { e.preventDefault(); controller.abort(); }
  };
  apply.onclick = () => {
    if (!best) return;
    dialog.close();
    document.dispatchEvent(new CustomEvent("apply-upload-speed", {detail:best.threads}));
  };
  start.onclick = async () => {
    if (controller || start.disabled) return;
    reset();
    if (start.disabled) return;
    const ctrl = controller = new AbortController();
    const results = [];
    const total = fileSize();
    busyUI(true);
    cancel.focus();
    status.textContent = custom() ? "กำลังส่งไฟล์จากเครื่องไปยัง Worker…" : "กำลังสร้างไฟล์ทดสอบบน Worker…";
    const headers = state.route ? {"X-Backup-Route":state.route} : {};
    let url = "/api/files/upload-benchmark";
    const options = {headers};
    if (custom()) {
      headers["Content-Type"] = "application/octet-stream";
      options.body = file.files[0];
    } else {
      url += "?sampleMB=" + size.value;
    }
    let complete = false;
    try {
      for await (const e of eventsFrom(url, ctrl.signal, options)) {
        if (e.stage === "ready") {
          target.textContent = e.account + " · " + (e.media ? "Media-only " : "") + "DC" + e.dc + " · " + bytes(e.size) + " ต่อรอบ";
          progress.hidden = false;
          continue;
        }
        if (e.stage === "complete") { complete = true; continue; }
        const row = rows.get(e.threads), index = profiles.indexOf(e.threads);
        if (!row) throw new Error("ผลการทดสอบไม่ตรงกับเวอร์ชันหน้าเว็บ กรุณารีเฟรช");
        active = row;
        const done = e.stage === "done";
        row.className = done ? "verified" : "testing";
        row.cells[3].textContent = e.done ? (e.bytesPerSecond / 1e6).toFixed(2) : "…";
        row.cells[4].textContent = e.seconds ? e.seconds.toFixed(2) : "…";
        progress.value = index + e.done / total;
        status.textContent = "แบบ " + label(index) + " · รอบ " + (index + 1) + "/4 · " + bytes(e.done) + " จาก " + bytes(total);
        if (done) results.push(e);
      }
      if (!complete || results.length !== 4) throw new Error("การเชื่อมต่อขาดหายก่อนทดสอบครบ");
      best = results.reduce((a, b) => b.seconds < a.seconds ? b : a);
      rows.get(best.threads).className = "best";
      const saved = results[0].seconds - best.seconds;
      status.className = "success";
      status.textContent = "แบบ " + label(profiles.indexOf(best.threads)) + " เร็วที่สุด · " +
        (best.bytesPerSecond / 1e6).toFixed(2) + " MB/s · " + best.seconds.toFixed(2) + " วินาที" +
        (saved >= 0.01 ? " · เร็วกว่าแบบ A " + saved.toFixed(2) + " วินาที" : "");
      apply.hidden = false;
    } catch (err) {
      active?.classList.remove("testing");
      status.className = ctrl.signal.aborted ? "" : "error";
      status.textContent = ctrl.signal.aborted ? "ยกเลิกการทดสอบแล้ว" : err.message;
      ctrl.abort();
    } finally {
      controller = null;
      start.textContent = "ทดสอบอีกครั้ง";
      busyUI(false);
    }
  };
})();
