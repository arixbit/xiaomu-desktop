// Only the video is visible. Xiaomu owns all controls and pointer input.
(() => {
  let active, style, last;
  window.__xiaomuLive = (paused, muted, volume) => {
    const videos = [...document.querySelectorAll("video")];
    const video = videos.sort((a,b) => b.videoWidth*b.videoHeight - a.videoWidth*a.videoHeight)[0];
    if (!video) { return false; }
    const fresh = video !== active;
    if (fresh) {
      active?.removeAttribute("data-xm-live");
      active = video;
      video.setAttribute("data-xm-live", "");
    }
    if (fresh || last?.volume !== volume) video.volume = volume;
    if (fresh || last?.muted !== muted) video.muted = muted;
    if (paused) video.pause();
    else if (fresh || last?.paused || video.paused) video.play().catch(() => {});
    last = {paused, muted, volume};
    if (!video.videoWidth || video.error) return false;
    if (!style?.isConnected) {
      style = document.createElement("style");
      style.textContent = `
        html, body { overflow:hidden!important; background:black!important }
        body * { visibility:hidden!important; pointer-events:none!important }
        body *:has(video[data-xm-live]) { transform:none!important; filter:none!important; contain:none!important; overflow:visible!important; clip-path:none!important }
        video[data-xm-live] { visibility:visible!important; position:fixed!important; inset:0!important; width:100vw!important; height:100vh!important; max-width:none!important; max-height:none!important; margin:0!important; transform:none!important; object-fit:contain!important; background:black!important; z-index:2147483647!important }
      `;
      document.head.appendChild(style);
    }
    return video.readyState >= 2 && video.videoWidth > 0;
  };
})();
