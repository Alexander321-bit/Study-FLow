"use strict";

const shell = document.getElementById("shell");
const busy = document.getElementById("busy");
const failure = document.getElementById("failure");
const legacyKey = "study-flow:plan:v1";
const worker = new Worker("./worker.js?v=sync1");
const waiting = [];
let changing = false;
let view = new AbortController();
const pages = new Set(["/", "/report", "/classroom"]);
let current = "/";

function showError(message) {
  busy.hidden = true;
  failure.hidden = false;
  failure.querySelector("p").textContent = message;
  shell.inert = true;
}

worker.onmessage = ({ data }) => {
  const operation = waiting.shift();
  if (data.error) operation.reject(new Error(data.error));
  else {
    operation.resolve(data.result);
    if (data.result?.saved) cloud.refresh();
  }
};
worker.onerror = event => {
  const message = "Ошибка загрузки Study Flow. Проверь поддержку WebAssembly и обнови страницу.";
  for (const op of waiting.splice(0)) op.reject(new Error(message));
  showError(message);
};

function callWorker(message) {
  return new Promise((resolve, reject) => {
    waiting.push({ resolve, reject });
    worker.postMessage(message);
  });
}

// Keep all views under the real static page so refresh and open-in-new-tab
// always load the application, even on a host without a routing fallback.
function siteURL(route) {
  const url = new URL("./plan.html", location.href);
  url.search = route.search;
  if (route.pathname !== "/") url.searchParams.set("page", route.pathname.slice(1));
  url.hash = route.hash;
  return url;
}
function currentRoute() {
  const url = new URL(location.href);
  const route = "/" + (url.searchParams.get("page") || "");
  url.searchParams.delete("page");
  return (pages.has(route) ? route : "/") + url.search + url.hash;
}

async function draw(source, address, replace, scroll) {
  const doc = new DOMParser().parseFromString(source, "text/html");
  if (!doc.querySelector("main")) throw Error(doc.body.textContent.slice(0, 240) || "Ошибка открытия плана.");
  const route = new URL(address, location.origin);
  if (!pages.has(route.pathname)) route.pathname = "/";
  current = route.pathname + route.search;
  const url = siteURL(route);
  if (url.href !== location.href) history[replace ? "replaceState" : "pushState"]({}, "", url);
  document.title = doc.title;
  const scripts = [...doc.querySelectorAll("script[src]")].map(s => s.getAttribute("src"));
  doc.querySelectorAll("script").forEach(s => s.remove());
  for (const link of doc.querySelectorAll("a[href]")) {
    const href = link.getAttribute("href");
    if (href.startsWith("#") || link.target) continue;
    const target = new URL(href, location.origin + current);
    if (target.origin !== location.origin || !pages.has(target.pathname)) continue;
    link.dataset.route = target.pathname + target.search + target.hash;
    link.href = siteURL(target);
  }
  view.abort();
  view = new AbortController();
  window.studyView = view;
  shell.replaceChildren(...doc.body.childNodes);
  const brand = shell.querySelector(".brand");
  if (brand) {
    const home = document.createElement("a");
    home.className = brand.className;
    home.href = "./";
    home.append(...brand.childNodes);
    brand.replaceWith(home);
  }
  for (const src of scripts) {
    if (!/^\/web\/js\/(calendar|import|app|forms)\.js$/.test(src)) continue;
    await new Promise((resolve, reject) => {
      const script = document.createElement("script");
      script.src = src;
      script.onload = () => { script.remove(); resolve(); };
      script.onerror = () => reject(Error("Не удалось загрузить элементы управления."));
      document.head.append(script);
    });
  }
  wireGoogle();
  const target = document.getElementById(decodeURIComponent(location.hash.slice(1)));
  if (target) target.scrollIntoView({block: "nearest"});
  else window.scrollTo(0, scroll);
}

async function navigate(path, method = "GET", body = "", replace = false) {
  if (changing) return;
  changing = true;
  const scroll = window.scrollY;
  const delay = setTimeout(() => { busy.hidden = false; }, 250);
  shell.inert = true;
  try {
    let url = new URL(path, location.origin);
    if (url.origin !== location.origin) throw Error("Неверная ссылка.");
    let result = await callWorker({method, path: url.pathname + url.search, body});
    if (result.status === 303) {
      url = new URL(result.location, location.origin);
      if (url.origin !== location.origin || !pages.has(url.pathname)) throw Error("Недопустимый адрес перехода.");
      result = await callWorker({method:"GET", path: url.pathname + url.search, body:""});
    }
    await draw(result.html, url.href, replace, method === "POST" && url.pathname === new URL(current, location.origin).pathname ? scroll : 0);
  } catch (error) {
    showError(error.message);
  } finally {
    clearTimeout(delay);
    busy.hidden = true;
    changing = false;
    shell.inert = !failure.hidden;
  }
}

shell.addEventListener("click", event => {
  const link = event.target.closest("a[data-route]");
  if (!link || event.defaultPrevented || event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  navigate(link.dataset.route);
});

shell.addEventListener("submit", event => {
  if (event.defaultPrevented) return;
  event.preventDefault();
  const form = event.target;
  const url = new URL(form.getAttribute("action") || current, location.origin + current);
  const values = new URLSearchParams();
  for (const [key, value] of new FormData(form, event.submitter)) {
    if (typeof value === "string") values.append(key, value);
  }
  if (form.method === "get") {
    url.search = values;
    navigate(url.href);
  } else {
    navigate(url.href, "POST", values.toString());
  }
});
window.addEventListener("popstate", () => {
  const path = currentRoute();
  if (path.split("#")[0] !== current) navigate(path, "GET", "", true);
});

function startOptions() {
  let legacy = "";
  try { legacy = localStorage.getItem(legacyKey) || ""; } catch {}
  return {type:"init", key:cloud.key, legacy:cloud.key === "current" ? legacy : "", zone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC", google: Boolean(webClient())};
}

const backup = document.getElementById("backup");
const restore = document.getElementById("restore");
const file = document.getElementById("database");
backup.onclick = async () => {
  const { data } = await callWorker({type:"export"});
  downloadPlan(data);
};
function downloadPlan(data) {
  const link = document.createElement("a");
  link.href = URL.createObjectURL(new Blob([data], {type:"application/octet-stream"}));
  link.download = "study-flow-" + new Date().toISOString().slice(0,10) + ".db";
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 30000);
}
restore.onclick = () => file.click();
file.onchange = async () => {
  const selected = file.files[0];
  file.value = "";
  if (!selected || changing) return;
  if (selected.size > 32*1024*1024) return alert("Выбери базу до 32 МБ.");
  if (!confirm("Заменить текущий план данными из файла? При синхронизации изменения попадут и в облако.")) return;
  const candidate = new Worker("./worker.js?v=sync1");
  shell.inert = true;
  try {
    const restore = new Uint8Array(await selected.arrayBuffer());
    await new Promise((resolve,reject) => {
      candidate.onmessage = ({data}) => data.error ? reject(Error(data.error)) : resolve();
      candidate.onerror = () => reject(Error("Не удалось прочитать файл."));
      candidate.postMessage({...startOptions(),restore});
    });
    location.reload();
  } catch (error) {
    alert(error.message);
    shell.inert = false;
  } finally {
    candidate.terminate();
  }
};

async function boot() {
  await cloud.init();
  const { migrated } = await callWorker(startOptions());
  if (migrated) {
    try { localStorage.removeItem(legacyKey); } catch {}
  }
  await navigate(currentRoute(), "GET", "", true);
  backup.disabled = restore.disabled = false;
  cloud.watch();
}
boot().catch(error => showError(error.message));
