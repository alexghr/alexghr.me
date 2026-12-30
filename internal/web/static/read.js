const MIN_READ_MS = 5000;

function isVisible() {
  return !document.hidden;
}

function currentScrollBucket() {
  const el = document.scrollingElement ?? document.documentElement;
  if (!el) {
    return 0;
  }

  const maxScroll = el.scrollHeight - el.clientHeight;
  if (maxScroll === 0) {
    return 0;
  }

  const scrollTop = el.scrollTop;
  const ratio = scrollTop / maxScroll;
  return Math.round(ratio * 4) * 25;
}

let visibleMs = 0;
let visibleSince = isVisible() ? Date.now() : null;
let maxScrollBucket = visibleSince !== null ? currentScrollBucket() : 0;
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
    visibleMs += now - visibleSince;
    visibleSince = null;
  }

  if (visibleMs >= MIN_READ_MS) {
    sent = true;
    document.removeEventListener("visibilitychange", handleVisibilityChange);
    window.removeEventListener("scroll", handleScroll);

    navigator.sendBeacon(
      "/api/read",
      JSON.stringify({
        path: location.pathname,
        readTime: Math.round(visibleMs),
        scrollPercent: maxScrollBucket,
      }),
    );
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
    handleScroll();
    flush();
  }
}

document.addEventListener("visibilitychange", handleVisibilityChange);
window.addEventListener("scroll", handleScroll)
