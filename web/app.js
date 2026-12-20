const $ = (selector) => document.querySelector(selector);
if ($("#sites")) {
  const upload = $("#upload"),
    form = $("#publish"),
    remove = $("#remove");
  const { slug, archive, ttl } = form.elements;
  const domain = location.host;
  let sites = [],
    timer;
  $(".avatar").textContent = $(
    ".account span + span",
  ).textContent[0].toUpperCase();
  function notify(message) {
    $("#toast").textContent = message;
    $("#toast").hidden = false;
    clearTimeout(timer);
    timer = setTimeout(() => ($("#toast").hidden = true), 3000);
  }
  let current,
    spaces = [],
    requestID = 0;
  const picker = $("#workspace");
  const settings = $("#settings");
  async function api(path = "", options = {}) {
    if (!current) throw Error("Select a workspace");
    return call("/api/sites" + path, {
      ...options,
      headers: { "X-Workspace": current.ID, ...options.headers },
    });
  }
  async function call(path, options = {}) {
    const response = await fetch(path, {
      ...options,
      headers: { "X-Aobako": "1", ...options.headers },
    });
    if (response.status === 401) location.reload();
    if (!response.ok) {
      const error = Error(await response.text());
      error.status = response.status;
      throw error;
    }
    if (response.status !== 204) return response.json();
  }
  function relative(ms) {
    for (const [unit, scale] of [
      ["d", 86400000],
      ["h", 3600000],
      ["m", 60000],
    ]) {
      if (ms >= scale) return Math.floor(ms / scale) + unit;
    }
    return "<1m";
  }
  function render() {
    const list = $("#sites"),
      query = $(".search input").value.trim().toLowerCase();
    list.replaceChildren();
    const active = sites.filter(
      (s) => !s.Expires || Date.parse(s.Expires) > Date.now(),
    );
    $("output").textContent = active.length;
    for (const site of active.filter(
      (s) =>
        s.Name.includes(query) || s.DisplayName?.toLowerCase().includes(query),
    )) {
      const row = $("#row").content.firstElementChild.cloneNode(true);
      const find = (sel) => row.querySelector(sel);
      find("a").href = site.URL;
      const title = site.DisplayName || site.Name;
      find("a").textContent = title;
      find("a").title = title;
      find(".tile").textContent = String.fromCodePoint(
        title.codePointAt(0),
      ).toUpperCase();
      find(".rename").onclick = () => editName(site);
      find(".url").textContent = new URL(site.URL).host;
      find(".size").textContent =
        site.Bytes < 1024
          ? site.Bytes + " B"
          : site.Bytes < 1048576
            ? (site.Bytes / 1024).toFixed(1) + " KB"
            : (site.Bytes / 1048576).toFixed(1) + " MB";
      find(".size").title = site.Files + " files";
      find("time").textContent =
        relative(Date.now() - Date.parse(site.Updated)) + " ago";
      find("time").title = new Date(site.Updated).toLocaleString();
      const left = Date.parse(site.Expires) - Date.now();
      const expiry = find(".expiry");
      const date = site.Expires
        ? new Date(site.Expires).toLocaleString()
        : "Never";
      expiry.querySelector("span").textContent = site.Expires
        ? "In " + relative(left)
        : "Never";
      expiry.title = "Change expiration · " + date;
      expiry.setAttribute("aria-label", site.Name + " · " + expiry.title);
      expiry.classList.toggle("soon", left < 86400000);
      expiry.onclick = () => editExpiry(site, date);
      const [copy, replace, footer, move, del] =
        row.querySelectorAll(".actions button");
      copy.onclick = async () => {
        try {
          await navigator.clipboard.writeText(site.URL);
          notify("URL copied");
        } catch {
          prompt("Copy URL", site.URL);
        }
      };
      replace.onclick = () => openUpload(site.Name);
      footer.onclick = () => editFooter(site);
      move.hidden = spaces.length < 2;
      move.onclick = () => openMove(site);
      del.onclick = () => {
        $("#remove p").textContent =
          site.Name + " will go offline immediately. This cannot be undone.";
        remove.showModal();
        $(".danger").onclick = async () => {
          try {
            await api("/" + site.Name, { method: "DELETE" });
            remove.close();
            refresh();
          } catch (e) {
            $("#remove p").textContent = e.message;
          }
        };
      };
      list.append(row);
    }
    if (!list.childElementCount) {
      const message = document.createElement("p");
      message.className = "empty";
      message.textContent = query
        ? "No matching previews."
        : "Publish your first preview with New preview.";
      list.append(message);
    }
  }
  async function refresh() {
    try {
      const id = ++requestID;
      const next = await api();
      if (id !== requestID) return;
      sites = next;
      render();
    } catch (e) {
      $("#sites").textContent = "Failed to load previews. " + e.message;
    }
  }
  function editName(site) {
    const dialog = $("#rename");
    const editor = dialog.querySelector("form");
    const field = editor.elements.displayName;
    const message = editor.querySelector('[role="alert"]');
    $("#rename-host").textContent = new URL(site.URL).host;
    field.placeholder = site.Name;
    field.value = site.DisplayName || "";
    message.textContent = "";
    editor.onsubmit = async (event) => {
      event.preventDefault();
      const save = editor.querySelector(".primary");
      save.disabled = true;
      try {
        await api("/" + site.Name + "/display-name", {
          method: "PUT",
          body: field.value.trim(),
        });
        dialog.close();
        await refresh();
        notify("Display name saved");
      } catch (error) {
        message.textContent = error.message;
      } finally {
        save.disabled = false;
      }
    };
    dialog.showModal();
  }
  const expiryForm = $("#expiry-editor form");
  const duration = expiryForm.elements.duration;
  for (const option of ttl.options) {
    duration.add(new Option(option.text, option.value));
  }
  function editExpiry(site, date) {
    const dialog = $("#expiry-editor");
    const message = expiryForm.querySelector('[role="alert"]');
    $("#expiry-site").textContent =
      new URL(site.URL).host + " · Expires: " + date;
    duration.value = "";
    message.textContent = "";
    expiryForm.onsubmit = async (event) => {
      event.preventDefault();
      const save = expiryForm.querySelector(".primary");
      save.disabled = true;
      try {
        await api("/" + site.Name + "/expiry?ttl=" + duration.value, {
          method: "PUT",
        });
        dialog.close();
        await refresh();
        notify("Expiration updated");
      } catch (error) {
        message.textContent = error.message;
      } finally {
        save.disabled = false;
      }
    };
    dialog.showModal();
  }
  function editFooter(site) {
    const dialog = $("#footer-editor");
    const editor = $("#edit-footer");
    const field = editor.elements.markdown;
    const message = editor.querySelector('[role="alert"]');
    $("#footer-site").textContent = new URL(site.URL).host;
    field.value = site.FooterMarkdown || "";
    message.textContent = "";
    $("#inherit").onclick = () => {
      field.value = "";
      editor.querySelector("details").open = true;
    };
    editor.onsubmit = async (event) => {
      event.preventDefault();
      const save = editor.querySelector(".primary");
      save.disabled = true;
      try {
        await api("/" + site.Name + "/footer", {
          method: "PUT",
          headers: { "Content-Type": "text/markdown; charset=utf-8" },
          body: field.value,
        });
        dialog.close();
        await refresh();
        notify("Footer saved");
      } catch (error) {
        message.textContent = error.message;
      } finally {
        save.disabled = false;
      }
    };
    dialog.showModal();
  }
  function openMove(site) {
    const dialog = $("#move");
    const editor = dialog.querySelector("form");
    const { workspace, label } = editor.elements;
    const message = editor.querySelector('[role="alert"]');
    $("#move-source").textContent = new URL(site.URL).host;
    const targets = spaces.filter((x) => x.ID !== current.ID);
    workspace.replaceChildren(...targets.map(workspaceOption));
    label.value = site.Name;
    message.textContent = "";
    function updateDestination() {
      const target = targets[workspace.selectedIndex];
      const host = target.Prefix + label.value;
      const tooLong = host.length > 63;
      label.setCustomValidity(tooLong ? "Choose a shorter subdomain." : "");
      $("#move-url").textContent = tooLong
        ? "Use at most " + (63 - target.Prefix.length) + " characters."
        : "New link: " + location.protocol + "//" + host + "." + domain;
      message.textContent = "";
    }
    workspace.onchange = label.oninput = updateDestination;
    updateDestination();
    editor.onsubmit = async (event) => {
      event.preventDefault();
      const save = editor.querySelector(".primary");
      save.disabled = true;
      try {
        const moved = await api("/" + site.Name + "/move", {
          method: "POST",
          body: JSON.stringify({
            Workspace: workspace.value,
            Name: label.value,
            Revision: site.Revision,
          }),
        });
        dialog.close();
        await select(moved.Workspace);
        notify("Moved to " + current.Name);
      } catch (error) {
        message.textContent =
          {
            400: "Choose a valid, non-reserved subdomain.",
            403: "You no longer have access to both workspaces.",
            404: "This preview is no longer available.",
            409: "That subdomain is taken. Choose another one.",
            412: "This preview has changed. Reload before moving it.",
          }[error.status] || error.message;
      } finally {
        save.disabled = false;
      }
    };
    dialog.showModal();
  }
  function openUpload(name = "") {
    form.reset();
    $("#new-display-name").hidden = !!name;
    slug.maxLength = 63 - current.Prefix.length;
    slug.value = name;
    slug.readOnly = !!name;
    $("#upload h2").textContent = name ? "Replace preview" : "New preview";
    $("#publish button.primary").textContent = name
      ? "Replace preview"
      : "Publish preview";
    $(".error").textContent = "";
    archive.onchange();
    slug.oninput();
    upload.showModal();
  }
  slug.oninput = () =>
    ($("#destination").textContent =
      current.Prefix + (slug.value || "…") + "." + domain);
  archive.onchange = () =>
    ($(".drop strong").textContent =
      archive.files[0]?.name || "Choose a ZIP or drop it here");
  $("#new").onclick = () => openUpload();
  document
    .querySelectorAll(".cancel")
    .forEach(
      (button) => (button.onclick = () => button.closest("dialog").close()),
    );
  form.onsubmit = async (e) => {
    e.preventDefault();
    const button = $("#publish button.primary");
    if (!slug.readOnly && sites.some((s) => s.Name === slug.value)) {
      $(".error").textContent =
        "Name already taken. Use Replace on the existing preview.";
      return;
    }
    button.disabled = true;
    const label = button.textContent;
    button.textContent = "Uploading…";
    try {
      const query = new URLSearchParams({ ttl: ttl.value });
      const displayName = form.elements.displayName.value.trim();
      if (!slug.readOnly && displayName) query.set("displayName", displayName);
      await api("/" + slug.value + "?" + query, {
        method: "PUT",
        headers: slug.readOnly ? {} : { "If-None-Match": "*" },
        body: archive.files[0],
      });
      upload.close();
      $(".search input").value = "";
      await refresh();
      notify("Preview published");
    } catch (e) {
      $(".error").textContent = e.message;
    } finally {
      button.disabled = false;
      button.textContent = label;
    }
  };
  $(".search input").oninput = render;

  function settingsUI() {
    const active = current;
    $("#identity").textContent = active.Name + " · " + active.ID;
    $("#members").hidden = active.ID.startsWith("u");
    const entries = (element, items, action) => {
      element.replaceChildren();
      for (const [name, value] of items) {
        const row = document.createElement("div"),
          button = document.createElement("button");
        row.textContent = name;
        button.textContent = action === "remove" ? "Remove" : "Revoke";
        button.onclick = () => mutate(action, value, settings);
        row.append(button);
        element.append(row);
      }
    };
    entries(
      $("#people"),
      (active.Members || []).map((x) => [x, x]),
      "remove",
    );
    entries(
      $("#keys"),
      (active.Tokens || []).map((x) => [x.Name, x.ID]),
      "revoke",
    );
  }
  async function select(id) {
    current = spaces.find((x) => x.ID === id) || spaces[0];
    picker.value = current.ID;
    $("#manage").hidden = current.Role !== "owner";
    $("#new").disabled = false;
    $(".hero h1").textContent =
      current === spaces[0] ? "Your previews" : current.Name;
    $(".hero small").textContent =
      current === spaces[0]
        ? "PERSONAL WORKSPACE"
        : "TEAM · " + current.Role.toUpperCase();
    sites = [];
    $(".search input").value = "";
    render();
    await refresh();
  }
  function workspaceOption(x) {
    return new Option(
      x.Name + (x.ID.startsWith("t") ? " · " + x.ID.slice(-5) : ""),
      x.ID,
    );
  }
  async function load(id) {
    spaces = await call("/api/workspaces");
    picker.replaceChildren(...spaces.map(workspaceOption));
    await select(id);
  }
  async function mutate(action, value, dialog) {
    const error = dialog.querySelector('[role="alert"]');
    error.textContent = "";
    try {
      const result = await call("/api/workspaces", {
        method: "POST",
        body: JSON.stringify({ Action: action, Value: value, ID: current.ID }),
      });
      if (result.Secret) {
        $("#secret").hidden = false;
        $("#secret input").value = result.Secret;
      }
      if (action === "create") dialog.close();
      await load(result.ID || current.ID);
      settingsUI();
    } catch (e) {
      error.textContent =
        action === "add"
          ? "Use an existing local account or an allowlisted OIDC email, including the prefix."
          : e.message;
    }
  }
  picker.onchange = () => select(picker.value);
  $("#manage").onclick = () => {
    settingsUI();
    settings.showModal();
  };
  settings.onclose = () => {
    $("#secret input").value = "";
    $("#secret").hidden = true;
    $("#settings [role=alert]").textContent = "";
  };
  $("#team").onclick = () => $("#create").showModal();
  for (const f of document.querySelectorAll("[data-action]")) {
    f.onsubmit = async (e) => {
      e.preventDefault();
      const input = f.querySelector("input");
      const button = f.querySelector("button:last-child");
      button.disabled = true;
      try {
        await mutate(f.dataset.action, input.value, f.closest("dialog"));
        input.value = "";
      } finally {
        button.disabled = false;
      }
    };
  }
  load().catch((e) => ($("#sites").textContent = e.message));
  setInterval(() => {
    if (current && !$("dialog[open]")) refresh();
  }, 30000);
}
