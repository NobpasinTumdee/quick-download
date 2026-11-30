// Connects once per service-worker start and then does NOTHING: no timers, no
// other API calls. If the worker is idled out, Chrome closes the port and the
// host logs EOF; if it is restarted later, a second host appears in the log.
const started = Date.now();
const port = chrome.runtime.connectNative('com.quickdownload.spike');
port.postMessage({ type: 'hello', swStarted: started });

port.onMessage.addListener(async (msg) => {
  switch (msg.cmd) {
    case 'report':
      port.postMessage({ type: 'report', swStarted: started, swUptimeMs: Date.now() - started });
      break;
    case 'disconnect':
      port.disconnect();
      break;
    case 'closeWindows':
      // Closing every window is the graceful way to quit Chrome.
      for (const w of await chrome.windows.getAll()) await chrome.windows.remove(w.id);
      break;
  }
});
