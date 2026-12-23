"use strict";
(() => {
  const loading = byId("worker-loading"), setup = byId("worker-setup"), library = byId("library");
  const form = byId("worker-form"), login = byId("setup-login"), path = byId("setup-path");
  const title = byId("worker-title"), lead = byId("setup-lead"), error = byId("worker-error");
  const open = byId("worker-open"), back = byId("worker-back"), save = byId("worker-save");
  const id = byId("setting-id"), hash = byId("setting-hash"), phone = byId("setting-phone"), clear = byId("clear-phone");
  const fields = { partSizeMB: "setting-size", downloadThreads: "setting-threads", parallelParts: "setting-parallel", maxThreads: "setting-max" };
  const uploadFields = {uploadThreads:"up-threads", uploadConnections:"up-connections", uploadParallelParts:"up-parts", uploadMaxThreads:"up-limit"};
  function showPlan() {
    const [threads, connections, parts, limit] = Object.values(uploadFields).map(key=>byId(key).valueAsNumber);
    const cap = Math.min(connections,limit), width = Math.min(parts,cap);
    const per = Math.min(threads, Math.floor(cap/width));
    byId("up-plan").textContent = !(width > 0 && per > 0) ? "กรอกจำนวนเต็มในช่วงที่กำหนด" :
      "ไฟล์ส่วนเดียวใช้สูงสุด " + Math.min(threads,cap) + " เธรด · ไฟล์หลายส่วนส่งได้ " + width + " ส่วนพร้อมกัน × " + per + " เธรด" +
      (width > 1 ? " · ใช้ดิสก์ชั่วคราวสูงสุด " + bytes(width * (byId("setting-size").valueAsNumber || 0) * 1e6) + " ต่อไฟล์ที่ขนาดนี้" : "");
  }
  for (const key of [...Object.values(uploadFields),"setting-size"]) byId(key).addEventListener("input",showPlan);
  let config, first = true, editing = false;
  const dc = byId("setting-upload-dc"), dcNote = byId("setting-dc-note");
  function showRouteNote() {
    const media = dc.value === "media4";
    dcNote.classList.toggle("trial", media);
    dcNote.textContent = media
      ? "ส่งไฟล์จากเครื่องและไฟล์จาก URL ผ่าน Media-only DC4 เท่านั้น หาก Telegram ปฏิเสธ งานจะหยุดโดยไม่สลับ DC"
      : dc.value === "0" ? "ใช้ DC ของบัญชีที่รับงาน ทั้งการอัปโหลดจากเครื่องและ URL"
      : "ใช้ DC ที่เลือกกับไฟล์และ URL ทุกงาน Telegram อาจปฏิเสธหรือเก็บไฟล์ที่ DC อื่น";
  }
  dc.onchange = showRouteNote;
  byId("upload-dc-control").onclick = () => open.click();

  function screen(step) {
    library.hidden = byId("mode").hidden = open.hidden = step !== 3;
    setup.hidden = step === 3;
    login.hidden = step !== 2;
    form.hidden = step !== 1;
    loading.hidden = true;
    path.hidden = !first;
    [...path.children].forEach((el, i) => {
      el.classList.toggle("complete", i + 1 < step);
      if (i + 1 === step) el.setAttribute("aria-current", "step");
      else el.removeAttribute("aria-current");
    });
    byId("setup-phone").hidden = byId("add-phone").hidden = !config.hasPhone;
    window.scrollTo(0, 0);
  }
  function edit() {
    editing = true;
    screen(1);
    form.reset();
    error.hidden = true;
    byId("setting-scraper").value = config.urlScraping || "";
    const missingTool = !config.hasFFmpeg ? "FFmpeg" : config.hasFFprobe === false ? "ffprobe" : "";
    byId("scraper-note").textContent = missingTool
      ? "ยังไม่พบ " + missingTool + " ใน PATH ของ Worker ติดตั้งก่อนใช้ MissAV ลิงก์ไฟล์โดยตรงยังใช้ได้"
      : "รองรับ HTTP และ HTTPS · Worker เติม /scraper ให้อัตโนมัติ และใช้ FFmpeg รวมวิดีโอเป็น MP4 เว้นว่างเพื่อปิด";
    byId("worker-upload-route").hidden = config.mode !== "telegram";
    dc.value = config.uploadMediaOnly ? "media4" : String(config.uploadDC || 0);
    showRouteNote();
    phone.disabled = false;
    back.hidden = !config.ready;
    title.textContent = "ตั้งค่า Worker";
    lead.textContent = first ? "ใส่ข้อมูลแอป Telegram แล้วบันทึกก่อนเข้าสู่ระบบ" :
      "ค่าใหม่จะมีผลกับงานถัดไป เปลี่ยน DC อัปโหลดหรือ URL Scraping ได้โดยไม่ต้องเชื่อมต่อบัญชีใหม่";
    save.textContent = first ? "บันทึกและดำเนินการต่อ" : "บันทึกการตั้งค่า";
    id.required = hash.required = !config.hasApp && config.mode === "telegram";
    byId("app-saved").hidden = !config.hasApp;
    id.placeholder = config.hasApp ? "ใช้ API ID เดิม" : "เช่น 12345678";
    hash.placeholder = config.hasApp ? "ใช้ API Hash เดิม" : "ตัวเลขและตัวอักษร 32 ตัว";
    phone.placeholder = config.hasPhone ? "ใช้เบอร์ที่บันทึกไว้" : "+66812345678";
    byId("phone-info").textContent = config.hasPhone ? "กรอกเบอร์ใหม่เพื่อเปลี่ยน หรือเว้นว่างเพื่อใช้เบอร์เดิม" : "ใส่รหัสประเทศด้วย เว้นว่างได้หากใช้ QR หรือ Bot Token";
    byId("clear-phone-label").hidden = !config.hasPhone;
    for (const [key, element] of Object.entries(fields)) byId(element).value = config[key];
    byId("upload-tuning").hidden = config.mode !== "telegram";
    for (const [key, element] of Object.entries(uploadFields)) {
      byId(element).disabled = config.mode !== "telegram";
      byId(element).value = config[key] ?? "";
    }
    showPlan();
  }
  clear.onchange = () => {
    phone.disabled = clear.checked;
    if (clear.checked) phone.value = "";
  };
  async function next(authenticated = false) {
    editing = false;
    if (!config.ready) return edit();
    if (config.mode === "telegram" && !authenticated) {
      const accounts = await api("/api/accounts");
      first = accounts.accounts.length === 0;
      if (first) {
        screen(2);
        title.textContent = "เข้าสู่ระบบ Telegram";
        lead.textContent = config.hasPhone ? "เพิ่มบัญชีด้วย QR เบอร์โทรที่บันทึกไว้ หรือ Bot Token" :
          "เพิ่มบัญชีแรกด้วย QR จากมือถือ หรือใช้ Bot Token จาก @BotFather";
        return;
      }
    }
    first = false;
    screen(3);
    await refresh();
    if (authenticated && state.mode === "telegram") byId("manage-accounts").click();
  }
  function failure(e) {
    if (editing) {
      error.textContent = e.message;
      error.hidden = false;
    } else {
      loading.hidden = false;
      loading.textContent = e.message + " · กรุณาโหลดหน้าใหม่";
    }
  }
  async function load() {
    config = await api("/api/config");
    await next();
  }
  document.addEventListener("telegram-signed-in", () => {
    if (!login.hidden) next(true).catch(failure);
  });
  byId("setup-edit").onclick = edit;
  open.onclick = () => editWorker();
  document.addEventListener("apply-upload-speed", e => editWorker(e.detail));
  async function editWorker(speed) {
    if (!byId("queue").hidden || state.remoteBusy || busy.size) return notice("รอให้งานเสร็จก่อนแก้ไขการตั้งค่า");
    try {
      config = await api("/api/config");
      edit();
      if (speed) {
        byId("up-threads").value = byId("up-connections").value = speed;
        byId("up-parts").value = 1;
        byId("up-limit").value = Math.max(speed, config.uploadMaxThreads);
        lead.textContent = "เลือกค่าที่เร็วที่สุดจากผลทดสอบแล้ว ตรวจค่าอัปโหลดแล้วกดบันทึกเพื่อใช้งาน";
        showPlan();
        byId("up-threads").focus();
      }
    } catch (e) { warn(e.message); }
  }
  back.onclick = () => {
    form.reset();
    next().catch(failure);
  };
  form.onsubmit = async e => {
    e.preventDefault();
    if (save.disabled) return;
    error.hidden = true;
    const body = { version: config.version, apiId: Number(id.value), apiHash: hash.value.trim(),
      urlScraping: byId("setting-scraper").value.trim(), phone: phone.value.trim(), clearPhone: clear.checked };
    for (const [key, element] of Object.entries(fields)) body[key] = byId(element).valueAsNumber;
    if (config.mode === "telegram") {
      for (const [key, element] of Object.entries(uploadFields)) body[key] = byId(element).valueAsNumber;
      body.uploadMediaOnly = dc.value === "media4";
      body.uploadDC = body.uploadMediaOnly ? 4 : Number(dc.value);
    }
    if (body.phone && !/^\+[1-9][0-9]{6,14}$/.test(body.phone))
      return failure(new Error("กรอกเบอร์พร้อมรหัสประเทศ เช่น +66812345678"));
    const label = save.textContent;
    save.textContent = "กำลังบันทึก…";
    save.disabled = back.disabled = true;
    try {
      const res = await fetch("/api/config", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
      const result = await res.json();
      if (!res.ok) throw new Error(result.error || "บันทึกไม่สำเร็จ");
      config = result;
      form.reset();
      delete partInput.dataset.initialized;
      state.canWrite = false;
      await next();
      notice("บันทึกการตั้งค่าแล้ว");
    } catch (err) { failure(err); }
    finally {
      save.disabled = back.disabled = false;
      save.textContent = label;
    }
  };
  load().catch(failure);
})();
