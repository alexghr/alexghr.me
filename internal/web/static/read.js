const MIN_READ_MS = 2000;

function isVisible() {
  return !document.hidden;
}

function getReferrer() {
  if (!document.referrer) {
    return "";
  }

  try {
    const url = new URL(document.referrer);
    if (
      (url.protocol === "http:" ||
        url.protocol === "https:" ||
        url.protocol === "android-app:") &&
      url.hostname
    ) {
      return `${url.protocol}//${url.hostname}`;
    }
  } catch {
    return "";
  }

  return "";
}

function getUtmSource() {
  try {
    const url = new URL(location.href);
    const value = (url.searchParams.get("utm_source") ?? "").trim();
    return value.slice(0, 128);
  } catch {
    return "";
  }
}

function currentScrollBucket() {
  const el = document.scrollingElement ?? document.documentElement;
  if (!el || el.scrollHeight <= 0 || el.clientHeight <= 0) {
    return 0;
  }

  const maxScroll = el.scrollHeight - el.clientHeight;
  if (maxScroll <= 0) {
    return 100;
  }

  const scrollTop = el.scrollTop;
  const ratio = Math.min(1, Math.max(0, scrollTop / maxScroll));
  return Math.round(ratio * 4) * 25;
}

let visibleMs = 0;
let visibleSince = isVisible() ? Date.now() : null;
let maxScrollBucket = 0;
let sent = false;

function handleScroll() {
  if (sent) {
    return;
  }

  const bucket = currentScrollBucket();
  if (bucket > maxScrollBucket) {
    maxScrollBucket = bucket;
  }
}

function flush() {
  if (sent) {
    return;
  }

  const now = Date.now();
  if (visibleSince !== null) {
    handleScroll();
    visibleMs += now - visibleSince;
    visibleSince = null;
  }

  if (visibleMs >= MIN_READ_MS) {
    sent = true;
    document.removeEventListener("visibilitychange", handleVisibilityChange);
    window.removeEventListener("scroll", handleScroll);
    window.removeEventListener("pagehide", flush);

    const payload = {
      path: location.pathname,
      readTime: Math.round(visibleMs),
      scrollPercent: maxScrollBucket,
      utmSource: getUtmSource(),
    };
    const referrer = getReferrer();
    if (referrer) {
      payload.referrer = referrer;
    }

    navigator.sendBeacon("/api/read", JSON.stringify(payload));
  }
}

function handleVisibilityChange() {
  if (sent) {
    return;
  }

  if (isVisible()) {
    if (visibleSince === null) {
      visibleSince = Date.now();
    }
    handleScroll();
  } else {
    flush();
  }
}

document.addEventListener("visibilitychange", handleVisibilityChange);
window.addEventListener("scroll", handleScroll);
window.addEventListener("pagehide", flush);
