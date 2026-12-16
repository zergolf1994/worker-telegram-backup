"use strict";

const benchDialog = byId("benchmark-dialog");
const benchStart = byId("bench-start");
const benchCancel = byId("bench-cancel");
const benchExport = byId("bench-export");
const benchMessage = byId("bench-message");
const previousTests = new Map();
let benchFile, benchController;
const benchRows = new Map();

function openBenchmark(f) {
  benchFile = f;
  const local = state.mode === "local";
  byId("bench-file").textContent = [f.name, bytes(f.size), f.parts.length + " ส่วน",
    local ? "ในเครื่อง" : "Telegram"].join(" · ");
  byId("bench-budget").textContent = "อ่านไฟล์เดิมทีละรอบ รวม " + bytes(4 * f.size) +
    " · ใช้พื้นที่ชั่วคราว " + bytes(f.size) + " ต่อรอบ";
  const context = ["จับเวลาตั้งแต่ตรวจส่วนไฟล์จนตรวจ SHA-256 ผ่าน ลบไฟล์ชั่วคราวทุกรอบ"];
  if (local) context.push("โหมดในเครื่องวัดการอ่านดิสก์เท่านั้น ค่าเธรด Telegram ไม่มีผล");
  else if (state.downloadLimit) context.push("เพดานรวม " + state.downloadLimit + " เธรดตามการตั้งค่า Worker");
  if (f.parts.length < 3) context.push("ไฟล์นี้โหลดพร้อมกันได้สูงสุด " + f.parts.length + " ส่วน");
  byId("bench-context").textContent = context.join(" · ");
  resetBench();
  const previous = previousTests.get(f.id);
  if (previous) finishBench(previous);
  benchDialog.showModal();
}

function resetBench() {
  benchRows.clear();
  const rows = byId("bench-rows");
  rows.replaceChildren();
  for (const p of state.benchmarkProfiles) {
    const row = node("tr");
    const name = node("th", "", p.name);
    name.scope = "row";
    const speed = node("td", "bench-speed", "—");
    const elapsed = node("td", "", "—");
    row.append(name, node("td", "", p.parts), node("td", "", p.threads), speed, elapsed);
    rows.append(row);
    benchRows.set(p.name, { row, speed, elapsed });
  }
  benchMessage.className = "";
  benchMessage.textContent = "ปิดการสตรีมและพักงานรับส่งไฟล์อื่นเพื่อให้เปรียบเทียบได้แม่นยำ";
  byId("bench-live").hidden = true;
  benchStart.textContent = "เริ่มทดสอบ 4 แบบ";
  benchExport.hidden = true;
}

function showRound(e) {
  const current = benchRows.get(e.name);
  const verified = e.stage === "verified";
  current.row.className = verified ? "verified" : "testing";
  if (e.done > 0) current.speed.textContent = (e.bytesPerSecond / 1e6).toFixed(2);
  current.elapsed.textContent = e.seconds.toFixed(2);
}

function finishBench(results) {
  for (const e of results) showRound(e);
  const best = results.reduce((a, b) => b.seconds < a.seconds ? b : a);
  const saved = results[0].seconds - best.seconds;
  const row = benchRows.get(best.name).row;
  row.classList.add("best");
  row.firstChild.append(icon("check"));
  benchMessage.className = "success";
  benchMessage.textContent = "แบบ " + best.name + " เร็วที่สุด · " + (best.bytesPerSecond / 1e6).toFixed(2) +
    " MB/s · " + best.seconds.toFixed(2) + " วินาที" +
    (saved >= .01 ? " · ประหยัดเวลา " + saved.toFixed(2) + " วินาทีเทียบกับ A" : "");
  benchStart.textContent = "ทดสอบอีกครั้ง";
  benchExport.hidden = false;
}

async function runBenchmark() {
  if (benchController) return;
  const controller = benchController = new AbortController();
  const results = [];
  resetBench();
  previousTests.delete(benchFile.id);
  benchStart.hidden = benchStart.disabled = byId("bench-close").disabled = true;
  benchCancel.hidden = byId("bench-live").hidden = false;
  benchCancel.focus();
  const bar = byId("bench-progress");
  const current = byId("bench-current");
  bar.value = 0;
  current.textContent = "กำลังเชื่อมต่อ Worker…";
  benchMessage.textContent = "เปิดหน้านี้ไว้จนกว่าจะทดสอบเสร็จ";
  let last = performance.now();
  const timer = setInterval(() => {
    const stalled = Math.floor((performance.now() - last) / 1000);
    if (stalled >= 10) current.textContent = "รอข้อมูลจาก Worker " + stalled + " วินาที";
  }, 1000);
  try {
    for await (const e of eventsFrom("/api/files/" + benchFile.id + "/benchmark", controller.signal)) {
      controller.signal.throwIfAborted();
      if (e.complete) {
        if (results.length !== 4) break;
        previousTests.set(benchFile.id, results);
        finishBench(results);
        return;
      }
      last = performance.now();
      showRound(e);
      const percent = Math.floor(e.done / e.total * 100);
      bar.value = percent;
      const status = {checking:"กำลังตรวจสอบส่วนไฟล์", verifying:"กำลังตรวจ SHA-256", verified:"ตรวจ SHA-256 ผ่านแล้ว"};
      current.textContent = "รอบ " + (results.length + 1) + "/4 · แบบ " + e.name + " · " +
        (status[e.stage] || percent + "% · " + bytes(e.done) + " จาก " + bytes(e.total));
      if (e.stage === "verified") results.push(e);
    }
    throw new Error("การทดสอบสิ้นสุดก่อนครบ 4 รอบ");
  } catch (err) {
    const canceled = controller.signal.aborted;
    benchMessage.className = canceled ? "" : "error";
    benchMessage.textContent = canceled ? "ยกเลิกการทดสอบแล้ว" :
      err instanceof TypeError ? "การเชื่อมต่อขาดหาย ตรวจสอบ Worker แล้วลองใหม่" : err.message;
    for (const item of benchRows.values()) {
      if (item.row.classList.contains("testing")) {
        item.row.className = "";
        item.speed.textContent = item.elapsed.textContent = "—";
      }
    }
    benchStart.textContent = "เริ่มใหม่ทั้ง 4 รอบ";
  } finally {
    clearInterval(timer);
    benchController = null;
    benchStart.hidden = benchStart.disabled = byId("bench-close").disabled = false;
    benchCancel.hidden = byId("bench-live").hidden = true;
    benchStart.focus();
  }
}

benchStart.onclick = runBenchmark;
benchCancel.onclick = () => benchController?.abort();
benchDialog.oncancel = event => {
  if (benchController) event.preventDefault();
};
benchExport.onclick = () => {
  const results = previousTests.get(benchFile.id);
  if (!results) return;
  const lines = ["profile,parts,threads_per_part,bytes,MB_per_second,Mbps,seconds"];
  for (const e of results) lines.push([e.name,e.parts,e.threads,e.total,
    (e.bytesPerSecond/1e6).toFixed(2),(e.bytesPerSecond*8/1e6).toFixed(2),e.seconds.toFixed(3)].join(","));
  const url = URL.createObjectURL(new Blob([lines.join("\r\n")], {type:"text/csv;charset=utf-8"}));
  saveLink(url, "benchmark-" + benchFile.id + ".csv");
  setTimeout(() => URL.revokeObjectURL(url), 60000);
};
