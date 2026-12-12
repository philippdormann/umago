// Dark mode follows the OS; ModeWatcher keeps it in sync afterwards.
// Kept in an external file so the document can ship a strict
// Content-Security-Policy with script-src 'self'.
try { if (matchMedia('(prefers-color-scheme: dark)').matches) document.documentElement.classList.add('dark') } catch (e) {}
try { localStorage.removeItem('up-theme') } catch (e) {}
