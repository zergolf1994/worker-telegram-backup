"use strict";

(() => {
  const endpoint = "/api/files/remote/jobs";
  const input = byId("remote-url"), panel = byId("remote-jobs"), list = byId("remote-list");
  const clear = byId("clear-remote"), offline = byId("remote-offline");
  const rows = new Map();
  let timer, version = 0, previous;

  function makeRow(id) {
    const row = node("article", "remote-job");
    const body = node("div", "remote-body");
    const title = node("div", "remote-title");
    const category = node("span"), name = node("bdi");
    const bar = node("progress");
    const meta = node("div", "remote-meta");
    const status = node("strong"), detail = node("span");
    const cancel = button("ยกเลิก", "close", "", () => remove(endpoint + "/" + id, cancel));
    title.append(category, name);
    meta.append(status, detail);
    body.append(title, bar, meta);
    row.append(body, cancel);
    return { row, bar, status, name, detail, category, cancel };
  }

  function paint(view, job) {
    const { stage, name, done, total, bytesPerSecond: rate } = job;
    const uploading = stage === "uploading";
    const confirming = uploading && done === total;
    const sending = state.mode === "telegram" ? "กำลังส่งเข้า Telegram" : "กำลังบันทึกในเครื่อง";
    const messages = {
      queued: "รอคิว", connecting: "กำลังเชื่อมต่อต้นทาง…", fetching: "กำลังรับไฟล์ชั่วคราว",
      scraping: "กำลังอ่านข้อมูลวิดีโอจาก MissAV…", hls: "กำลังดาวน์โหลดวิดีโอ HLS",
      merging: "กำลังรวมวิดีโอเป็น MP4…",
      reencoding: "กำลังเข้ารหัสใหม่เป็น H.264/AAC หลังรวมแบบเดิมไม่สำเร็จ…",
      verifying: "กำลังตรวจภาพ เสียง และความยาว MP4…",
      uploading: confirming ? "กำลังรอยืนยันการบันทึก" : sending,
      cancelling: "กำลังยกเลิก…", done: "อัปโหลดสำเร็จ", cancelled: "ยกเลิกแล้ว", error: "อัปโหลดไม่สำเร็จ"
    };
    view.row.dataset.stage = stage;
    view.name.textContent = name;
    view.category.textContent = labels[job.channel];
    view.cancel.hidden = !!job.finishedAt || stage === "cancelling";
    view.cancel.setAttribute("aria-label", "ยกเลิกการอัปโหลด " + name);
    view.bar.hidden = !["connecting", "fetching", "scraping", "hls", "merging", "reencoding", "verifying", "uploading"].includes(stage);
    view.bar.setAttribute("aria-label", "ความคืบหน้า " + name);
    if (uploading) {
      view.bar.max = total;
      view.bar.value = done;
    } else if (stage === "hls" && job.segmentCount) {
      view.bar.max = job.segmentCount;
      view.bar.value = job.segments || 0;
    } else view.bar.removeAttribute("value");
    view.status.textContent = messages[stage];
    const info = [];
    if (state.mode === "telegram") {
      const ids = job.storageDCs || [];
      const result = stage === "done" ? " → " + storageDCLabel(ids, job.unknownDCs) : "";
      info.push(uploadDCLabel(job.uploadDC, job.uploadMediaOnly) + result);
      view.detail.classList.toggle("mismatch", job.uploadDC > 0 && ids.some(id => id !== job.uploadDC));
    }
    if (job.error) info.push(job.error);
    if (job.reencoded && (uploading || stage === "done" || stage === "verifying")) info.push("เข้ารหัสใหม่ H.264/AAC");
    if (stage === "done") info.push(bytes(total), Math.ceil(total / job.partSize) + " ส่วน");
    if (stage === "queued" || stage === "connecting") info.push(bytes(job.partSize) + " ต่อส่วน");
    if (stage === "fetching") info.push("ต้นทางไม่แจ้งขนาด", bytes(done));
    if (stage === "hls" && job.segmentCount) info.push((job.segments || 0) + " / " + job.segmentCount + " ชิ้น", bytes(done));
    if (uploading) info.push(Math.floor(done / total * 100) + "%", bytes(done) + " / " + bytes(total));
    if (rate && !confirming && (uploading || stage === "fetching" || stage === "hls")) {
      info.push("เฉลี่ย " + bytes(rate) + "/s");
      if (uploading) info.push("เหลือประมาณ " + duration((total - done) / rate));
    }
    if (job.finishedAt) info.push(dateFormat.format(new Date(job.finishedAt)));
    view.detail.textContent = info.join(" · ");
  }

  function renderJobs(jobs) {
    const pending = jobs.filter(j => !j.finishedAt).length;
    state.remoteBusy = pending > 0;
    panel.hidden = !jobs.length;
    clear.hidden = pending === jobs.length;
    byId("remote-count").textContent = pending ? (pending > 1 ? "รอคิว " + (pending - 1) + " งาน" : "1 งาน") : "ประวัติล่าสุด";
    const ids = new Set(jobs.map(j => j.id));
    for (const [id, view] of rows) {
      if (ids.has(id)) continue;
      view.row.remove();
      rows.delete(id);
    }
    jobs.forEach((job, index) => {
      if (!rows.has(job.id)) rows.set(job.id, makeRow(job.id));
      const view = rows.get(job.id);
      paint(view, job);
      // Keep the cancel button focused while progress changes.
      if (list.children[index] !== view.row) list.insertBefore(view.row, list.children[index] || null);
    });
  }

  async function poll() {
    clearTimeout(timer);
    if (document.hidden || !state.mode) return;
    const serial = ++version;
    try {
      const jobs = await api(endpoint);
      if (serial !== version) return;
      offline.hidden = true;
      const finished = new Set(jobs.filter(j => j.finishedAt).map(j => j.id));
      // Refresh the library on transitions only, including jobs submitted in other tabs.
      const changed = previous
        ? jobs.some(j => j.finishedAt && !previous.finished.has(j.id)) ||
          previous.active.some(id => !jobs.some(j => j.id === id))
        : finished.size > 0 && (state.files.some(f => f.state === "uploading") ||
          jobs.some(j => j.fileId && !state.files.some(f => f.id === j.fileId)));
      previous = { finished, active: jobs.filter(j => !j.finishedAt).map(j => j.id) };
      renderJobs(jobs);
      if (changed) await refresh();
    } catch {
      if (serial === version) offline.hidden = false;
    } finally {
      if (serial === version) timer = setTimeout(poll, !offline.hidden ? 3000 : state.remoteBusy ? 1000 : 10000);
    }
  }

  async function remove(url, trigger) {
    trigger.disabled = true;
    try { await api(url, "DELETE"); }
    catch (error) { notice(error.message); }
    finally { trigger.disabled = false; poll(); }
  }
  clear.onclick = () => remove(endpoint, clear);

  byId("remote-form").onsubmit = async event => {
    event.preventDefault();
    if (byId("remote-submit").disabled || !validSize()) return;
    const url = input.value.trim();
    if (!/^https?:\/\//i.test(url)) return warn("กรุณาใช้ลิงก์ไฟล์ที่ขึ้นต้นด้วย http:// หรือ https://");
    const body = { url, channel: state.channel };
    if (partInput.value) body.partSizeMB = partInput.valueAsNumber;
    const headers = { "Content-Type": "application/json" };
    if (state.route) headers["X-Backup-Route"] = state.route;
    state.remoteSubmitting = true;
    updateUploadControls();
    warn();
    try {
      const res = await fetch("/api/files/remote?background=1", {
        method: "POST", headers, body: JSON.stringify(body)
      });
      const job = await res.json();
      if (res.status !== 202 || !job.id) return warn(job.error || "เพิ่มงานไม่ได้ กรุณาตรวจคิวอีกครั้ง");
      input.value = "";
      state.remoteBusy = true;
      notice("เข้าคิวแล้ว · ปิดหน้าเว็บได้ขณะ Worker ทำงาน");
      list.scrollTop = 0;
    } catch {
      warn("ยังไม่ได้รับการยืนยันจาก Worker กรุณาตรวจคิวก่อนส่งลิงก์ซ้ำ");
    } finally {
      state.remoteSubmitting = false;
      updateUploadControls();
      poll();
    }
  };

  document.addEventListener("files-loaded", poll);
  document.addEventListener("visibilitychange", poll);
  window.addEventListener("pageshow", event => { if (event.persisted) poll(); });
})();
