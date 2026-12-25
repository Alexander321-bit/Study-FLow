"use strict";

importScripts("./wasm_exec.js", "./sql-wasm.js");

let storage;
let version = 0;
let planKey = "current";
let engine;
let googleToken = "";
let expires = 0;

// The browser keeps one snapshot per origin. Compare the version in the
// read/write transaction, so an older tab cannot overwrite another tab.
function openStorage() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open("study-flow", 1);
    req.onupgradeneeded = () => req.result.createObjectStore("plans");
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

function getPlan() {
  return new Promise((resolve, reject) => {
    const tx = storage.transaction("plans", "readonly");
    const read = tx.objectStore("plans").get(planKey);
    read.onsuccess = () => resolve(read.result);
    read.onerror = () => reject(read.error);
  });
}

function savePlan(data) {
  return new Promise((resolve, reject) => {
    const tx = storage.transaction("plans", "readwrite");
    const plans = tx.objectStore("plans");
    const check = plans.get(planKey);
    let conflict = false;
    check.onsuccess = () => {
      if ((check.result?.version || 0) !== version) {
        conflict = true;
        tx.abort();
        return;
      }
      plans.put({ version: version + 1, data, revision: check.result?.revision, dirty: true }, planKey);
    };
    tx.oncomplete = () => {
      version++;
      resolve();
    };
    tx.onabort = () => reject(new Error(conflict
      ? "План уже изменён в другой вкладке. Обнови страницу перед повтором."
      : "Изменения не сохранены. Проверь свободное место и доступ к хранилищу браузера."));
  });
}

function resetPragmas(db) {
  // sql.js reopens the connection on export().
  db.run("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF");
}

function snapshot() {
  const bytes = studyDB.export();
  resetPragmas(studyDB);
  return bytes;
}

async function start({ zone, legacy, google, restore, key = "current", validateOnly = false }) {
  planKey = key;
  storage = await openStorage();
  const saved = await getPlan();
  version = saved?.version || 0;
  const bytes = restore || saved?.data;
  if (restore && restore.length > 32 * 1024 * 1024) throw Error("База больше 32 МБ.");
  const [SQL, response] = await Promise.all([initSqlJs(), fetch("./planner.wasm")]);
  if (!response.ok) throw Error("Не удалось загрузить планировщик.");
  self.studyDB = new SQL.Database(bytes);
  resetPragmas(studyDB);
  // Only restore a Study Flow file. Reject active schema objects before
  // running any of the application's migrations or looking at a plan.
  if (restore || (key !== "current" && bytes)) {
    const valid = studyDB.exec(`SELECT
      (SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('tasks','availability','settings','history'))=4
      AND NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type IN ('trigger','view') OR sql LIKE 'CREATE VIRTUAL%')`);
    if (valid[0]?.values[0][0] !== 1 || studyDB.exec("PRAGMA quick_check")[0]?.values[0][0] !== "ok") {
      throw Error("Проверь, что выбрана резервная копия Study Flow.");
    }
  }
  self.studyZone = zone;
  self.studyLegacy = bytes ? "" : legacy;
  self.studyGoogle = google;
  const go = new Go();
  const { instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject);
  await new Promise((resolve, reject) => {
    self.studyReady = error => error ? reject(new Error(error)) : resolve();
    go.run(instance).then(() => reject(Error("Планировщик остановлен.")), reject);
  });
  const result = await request("GET", "/", "");
  if (result.status !== 200) throw Error("Не удалось прочитать данные Study Flow.");
  if (!validateOnly && (!bytes || restore)) await savePlan(snapshot());
  return { migrated: Boolean(!bytes && legacy) };
}

function request(method, path, body) {
  if (Date.now() >= expires) googleToken = "";
  return new Promise(resolve => studyRequest(method, path, body, googleToken, resolve));
}

async function handle(message) {
  if (message.type === "init") return start(message);
  if (message.type === "export") return { data: snapshot() };
  if (message.type === "token") {
    googleToken = message.token;
    expires = Date.now() + message.seconds * 1000;
    return {};
  }
  const { method, path, body } = message;
  if (path === "/classroom/disconnect") googleToken = "";
  if (method === "GET" && (await getPlan())?.version !== version) {
    throw Error("Другая вкладка изменила план. Обнови страницу, чтобы увидеть изменения.");
  }
  const result = await request(method, path, body);
  if (method === "POST" && result.status === 303 && path !== "/classroom/disconnect") {
    await savePlan(snapshot());
    result.saved = true;
  }
  return result;
}

let queue = Promise.resolve();
self.onmessage = event => {
  queue = queue.then(async () => {
    try {
      const result = await handle(event.data);
      self.postMessage({ result });
    } catch (error) {
      self.postMessage({ error: error.message || "Не удалось сохранить план." });
      self.close();
    }
  });
};
