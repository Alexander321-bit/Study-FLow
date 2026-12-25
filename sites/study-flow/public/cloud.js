"use strict";

const cloud = (() => {
  const config = window.studyCloudConfig;
  const status = document.getElementById("sync-status");
  const button = document.getElementById("account-button");
  const resolvePlan = document.getElementById("resolve-plan");
  const dialog = document.getElementById("signin");
  const form = document.getElementById("email-login");
  const email = form.elements.email;
  const otp = form.elements.otp;
  const submit = form.querySelector("[type=submit]");
  const hint = form.querySelector("p");
  let client, account, db, running;
  let key = "current";
  let blocked = false;

  function login() {
    form.reset();
    email.readOnly = false;
    otp.disabled = otp.parentElement.hidden = true;
    submit.textContent = "Получить код";
    hint.textContent = "При первом входе создадим аккаунт. Локальный план останется в браузере.";
    dialog.showModal();
    email.focus();
  }

  function loginError(error, sending) {
    const code = error.code;
    if (error.status === 429 || code === "over_email_send_rate_limit") {
      return "Лимит запросов исчерпан. Подожди перед повторной попыткой.";
    }
    if (code === "email_address_invalid") return "Проверь адрес электронной почты.";
    if (code === "email_address_not_authorized") return "Почтовый сервис пока разрешает отправку только участникам проекта.";
    if (code === "otp_expired") return "Код неверный или устарел. Запроси новый код.";
    if (code === "signup_disabled" || code === "otp_disabled") return "Регистрация или вход по коду временно отключены.";
    if (!error.status) {
      return "Нет связи с сервисом входа. Проверь соединение и повтори попытку.";
    }
    const reason = /^[a-z_]{1,60}$/.test(code) ? " · " + code : "";
    const detail = " (" + error.status + reason + ").";
    if (sending && /sending (confirmation|magic link|otp) email/i.test(error.message)) {
      return "Почтовый сервис не смог отправить код" + detail;
    }
    return (sending ? "Не удалось запросить код" : "Не удалось подтвердить вход") + detail;
  }

  form.onsubmit = async event => {
    event.preventDefault();
    if (submit.disabled) return;
    submit.disabled = true;
    const address = email.value.trim();
    try {
      if (otp.disabled) {
        const { error } = await client.auth.signInWithOtp({email:address});
        if (error) throw error;
        email.readOnly = true;
        otp.disabled = otp.parentElement.hidden = false;
        hint.textContent = "Введи код из письма. Проверь также папку «Спам».";
        submit.textContent = "Войти";
        otp.focus();
      } else {
        const { error } = await client.auth.verifyOtp({email:address, token:otp.value.trim(), type:"email"});
        if (error) throw error;
        location.reload();
      }
    } catch (error) {
      hint.textContent = loginError(error, otp.disabled);
    } finally {
      submit.disabled = false;
    }
  };
  document.getElementById("cancel-login").onclick = () => dialog.close();

  function read(id) {
    return new Promise((resolve,reject) => {
      const req = db.transaction("plans").objectStore("plans").get(id);
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
  }

  // A sync can finish after another tab or the planner has committed an edit.
  function replace(before, after, archive = false) {
    return new Promise((resolve,reject) => {
      const tx = db.transaction("plans","readwrite");
      const plans = tx.objectStore("plans");
      const req = plans.get(key);
      req.onsuccess = () => {
        if (req.result?.version !== before?.version || req.result?.revision !== before?.revision) {
          tx.abort();
          return;
        }
        if (archive && before) plans.put(before, key + ":backup");
        plans.put(after, key);
      };
      tx.oncomplete = resolve;
      tx.onabort = () => reject(Error("План изменился во время синхронизации."));
    });
  }

  function encode(bytes) {
    let binary = "";
    for (let i = 0; i < bytes.length; i += 16384) {
      binary += String.fromCharCode(...bytes.subarray(i,i + 16384));
    }
    return btoa(binary);
  }

  async function pull(local, revision) {
    const {data, error} = await client.from("study_plans").select("snapshot")
      .eq("owner_id", account.id).eq("revision", revision).single();
    if (error) throw error;
    const bytes = Uint8Array.from(atob(data.snapshot), c => c.charCodeAt(0));
    if (bytes.length > 32*1024*1024 || !bytes.length) throw Error("Недопустимый размер плана.");
    // Validate using the same SQLite and Go initialization as file restore.
    const candidate = new Worker("./worker.js?v=sync1");
    try {
      await new Promise((resolve,reject) => {
        candidate.onmessage = ({data}) => data.error ? reject(Error(data.error)) : resolve();
        candidate.onerror = () => reject(Error("Не удалось открыть облачный план."));
        candidate.postMessage({...startOptions(),key,restore:bytes,validateOnly:true,legacy:""});
      });
    } finally {
      candidate.terminate();
    }
    await replace(local, {data:bytes, version:(local?.version || 0)+1, revision, dirty:false}, true);
  }

  async function push(local, expected) {
    const { data, error } = await client.rpc("save_study_plan", {
      client_owner:account.id, expected, content:encode(local.data)
    });
    if (error) throw error;
    if (!data) return false;
    // Keep any edits made while uploading marked for the next synchronization.
    const latest = await read(key);
    if (latest.revision !== local.revision) return false;
    await replace(latest, {...latest, revision:data, dirty:latest.version !== local.version});
    return true;
  }

  async function sync(initial) {
    const local = await read(key);
    const {data, error} = await client.from("study_plans").select("revision,saved_at")
      .eq("owner_id", account.id).maybeSingle();
    if (error) throw error;
    const remote = data?.revision || null;
    if (local && !remote && local.revision) {
      status.textContent = "Облачная версия недоступна. Местная копия сохранена.";
      return;
    }
    if (local?.dirty && (local.revision || null) !== remote) {
      status.textContent = "Две версии плана. Выбери, какую оставить.";
      resolvePlan.hidden = false;
      resolvePlan.onclick = async () => {
        if (running) return;
        const useCloud = confirm("Загрузить план из облака от " + new Date(data.saved_at).toLocaleString() +
          "? Локальная версия останется в резервной копии. Чтобы оставить местную версию, нажми «Отмена».");
        if (!useCloud && !confirm("Заменить облачный план версией с этого устройства?")) return;
        shell.inert = true;
        resolvePlan.disabled = true;
        try {
          if (useCloud) await pull(local, remote);
          else if (!await push(local, remote)) throw Error("Облачный план изменился. Обнови страницу.");
          location.reload();
        } catch (err) {
          shell.inert = false;
          resolvePlan.disabled = false;
          alert("Планы изменились или связь прервалась. Обнови страницу.");
        }
      };
      blocked = true;
      return;
    }
    if (remote && remote !== local?.revision) {
      if (!initial) {
        status.textContent = "В облаке новый план. Обнови страницу для загрузки.";
        return;
      }
      await pull(local, remote);
    } else if (local?.dirty) {
      if (!await push(local, remote)) throw Error("План изменился.");
    } else if (!remote && !local) {
      const guest = await read("current");
      if (guest && confirm("Сохранить план этого браузера в аккаунте " + account.email +
        "? В него войдут и задания из Classroom. Отмена — начать с пустого плана.")) {
        await replace(null, {data:guest.data,version:1,revision:null,dirty:true});
      }
      return;
    }
    status.textContent = (await read(key))?.dirty ? "Сохранено на устройстве" : account.email + " · План синхронизирован";
  }

  function refresh(initial = false) {
    if (!account || blocked) return;
    if (running) return running.then(() => refresh(initial));
    running = sync(initial).catch(async () => {
      status.textContent = "Сохранено на устройстве. Повторим синхронизацию позже.";
      if (initial && !await read(key)) {
        status.textContent = "Облачный план недоступен";
        throw Error("Не удалось загрузить план аккаунта. Проверь интернет и обнови страницу.");
      }
    }).finally(() => { running = null; });
    return running;
  }

  async function init() {
    if (!config?.url || !config.key?.startsWith("sb_publishable_")) return;
    await new Promise((resolve,reject) => {
      const script = document.createElement("script");
      script.src = "./supabase.js";
      script.onload = resolve;
      script.onerror = () => reject(Error("Не удалось загрузить вход в Study Flow."));
      document.head.append(script);
    });
    client = supabase.createClient(config.url, config.key, {
      auth:{detectSessionInUrl:false}, global:{fetch:(url,options) => fetch(url,{...options,cache:"no-store",signal:AbortSignal.timeout(25000)})}
    });
    document.getElementById("account").hidden = false;
    const session = await client.auth.getSession();
    account = session.data.session?.user;
    client.auth.onAuthStateChange((event, session) => {
      if (account?.id !== session?.user.id) {
        blocked = true;
        shell.replaceChildren();
        location.reload();
      }
    });
    if (!account) {
      status.textContent = "План на устройстве";
      button.onclick = login;
      return;
    }
    key = "account:" + account.id;
    status.textContent = "Открываем план…";
    button.textContent = "Выйти";
    button.onclick = async () => {
      if (db && (await read(key))?.dirty && !confirm("Есть изменения только на этом устройстве. Отправить их можно после повторного входа. Выйти?")) return;
      const {error} = await client.auth.signOut({scope:"local"});
      if (error) status.textContent = "Не удалось выйти. Проверь соединение.";
    };
    db = await new Promise((resolve,reject) => {
      const req = indexedDB.open("study-flow",1);
      req.onupgradeneeded = () => req.result.createObjectStore("plans");
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
    await refresh(true);
    const previous = document.getElementById("previous");
    previous.hidden = !await read(key + ":backup");
    previous.onclick = async () => downloadPlan((await read(key + ":backup")).data);
  }

  function watch() {
    if (!account) return;
    refresh();
    window.addEventListener("online", () => refresh());
    window.addEventListener("focus", () => refresh());
    setInterval(() => { if (!document.hidden) refresh(); }, 60000);
  }
  return { init, watch, refresh, get key() { return key; } };
})();
