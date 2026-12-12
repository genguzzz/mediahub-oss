/*
 * Retired. An earlier build installed a 115 connection guard here; a service worker can only pass media
 * Range requests through unchanged (fetch with an init drops the Range header), so it could not limit
 * connections and it broke playback. This version intercepts nothing and unregisters itself; keep the
 * file until browsers that installed the old one have updated.
 */
self.addEventListener('install', () => self.skipWaiting())
self.addEventListener('activate', e => e.waitUntil(self.registration.unregister()))
