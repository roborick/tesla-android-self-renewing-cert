var img = document.getElementById("image");
var canvas = document.getElementById("canvas");
var statsElement = document.getElementById('stats');
img.style.display = "none";
canvas.style.display = "block";

canvas.width = window.innerWidth;
canvas.height = window.innerHeight;

const worker = new Worker('h264WebCodecsWorker.js');
const offscreenCanvas = canvas.transferControlToOffscreen();

worker.postMessage({ canvas: offscreenCanvas, displayWidth: displayWidth, displayHeight: displayHeight, windowWidth: window.innerWidth, windowHeight: window.innerHeight }, [offscreenCanvas]);

worker.onmessage = function (event) {
  if (event.data.error) {
    if (event.data.closed) requestKeyframe();
    return;
  }
  updateStatsDisplay(event.data);
};

// The Pi sends a fresh keyframe to every new connection, which restarts decoding.
let lastReconnect = 0;
function requestKeyframe() {
  const wait = Math.max(0, lastReconnect + 2000 - Date.now());
  lastReconnect = Date.now() + wait;
  setTimeout(() => displaySocket.refresh(), wait);
}

function updateStatsDisplay(stats) {

  if (statsElement) {
    statsElement.textContent = 'Skipped Frames: ' + stats.skippedFrames + ' Buffer size: ' + stats.bufferLength;
  }
}

function drawDisplayFrame(arrayBuffer) {
  worker.postMessage({ h264Data: arrayBuffer });
}