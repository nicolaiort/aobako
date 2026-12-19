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
  async function api(path = "", options = {}) {
    const response = await fetch("/api/sites" + path, {
      ...options,
      headers: { "X-Aobako": "1", ...options.headers },
    });
    if (response.status === 401) location.reload();
    if (!response.ok) throw Error(await response.text());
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
    for (const site of active.filter((s) => s.Name.includes(query))) {
      const row = $("#row").content.firstElementChild.cloneNode(true);
      const find = (sel) => row.querySelector(sel);
      find("a").href = site.URL;
      find("a").textContent = site.Name;
      find(".tile").textContent = site.Name[0].toUpperCase();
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
      find(".expiry").textContent = site.Expires
        ? "In " + relative(left)
        : "Never";
      if (site.Expires) {
        find(".expiry").title = new Date(site.Expires).toLocaleString();
        find(".expiry").classList.toggle("soon", left < 86400000);
      }
      const [copy, replace, del] = row.querySelectorAll("button");
      copy.onclick = async () => {
        try {
          await navigator.clipboard.writeText(site.URL);
          notify("URL copied");
        } catch {
          prompt("Copy URL", site.URL);
        }
      };
      replace.onclick = () => openUpload(site.Name);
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
      sites = await api();
      render();
    } catch (e) {
      $("#sites").textContent = "Failed to load previews. " + e.message;
    }
  }
  function openUpload(name = "") {
    form.reset();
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
    ($("#destination").textContent = (slug.value || "…") + "." + domain);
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
      await api("/" + slug.value + "?ttl=" + ttl.value, {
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
  refresh();
  setInterval(refresh, 30000);
}
