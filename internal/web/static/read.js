const MIN_READ_MS = 5000;

const start = Date.now();
let sent = false;

function handleVisbilityChange() {
  if (document.hidden && !sent) {
    const readTime = Date.now() - start;
    const scrollPercent = Math.round(document.scrollingElement.scrollTop / Math.max(1, document.scrollingElement.scrollTopMax))
    const path = location.pathname;
    const query = location.search;
    const fragment = location.hash;

    if (dt >= MIN_READ_MS) {
      sent = true;
      navigator.sendBeacon("/api/read", {
        readTime,
        scrollPercent,
        path,
        query,
        fragment
      });
    }
  }
}

document.addEventListener("visibilitychange", handleVisbilityChange);
