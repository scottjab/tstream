// tstream Viewer - HLS playback + Chat
(function () {
    'use strict';

    // ==================== DOM Elements ====================
    var video = document.getElementById('video');
    var chatMessages = document.getElementById('chat-messages');
    var chatForm = document.getElementById('chat-form');
    var chatInput = document.getElementById('chat-input');
    var offlineOverlay = document.getElementById('offline-overlay');
    var videoOverlay = document.getElementById('video-overlay');
    var liveBadge = document.getElementById('live-badge');
    var overlayViewerCount = document.getElementById('overlay-viewer-count');
    var viewerCount = document.getElementById('viewer-count');
    var chatUserCount = document.getElementById('chat-user-count');
    var streamerName = document.getElementById('streamer-name');
    var uptimeEl = document.getElementById('uptime');
    var toastContainer = document.getElementById('toast-container');

    // ==================== State ====================
    var hls = null;
    var isLive = false;
    var liveStartTime = null;
    var uptimeInterval = null;
    var statusPollTimer = null;
    var chatWs = null;
    var chatReconnectDelay = 1000;
    var chatAutoScroll = true;

    // ==================== Toast Notifications ====================
    function showToast(message, type) {
        if (!toastContainer) return;
        var toast = document.createElement('div');
        toast.className = 'toast' + (type ? ' toast-' + type : '');
        toast.textContent = message;
        toastContainer.appendChild(toast);
        setTimeout(function () {
            toast.classList.add('toast-out');
            setTimeout(function () {
                if (toast.parentNode) toast.parentNode.removeChild(toast);
            }, 300);
        }, 3000);
    }

    // ==================== Time Formatting ====================
    function formatTime(date) {
        var h = date.getHours().toString();
        var m = date.getMinutes().toString();
        if (h.length < 2) h = '0' + h;
        if (m.length < 2) m = '0' + m;
        return h + ':' + m;
    }

    function formatUptime(seconds) {
        var hrs = Math.floor(seconds / 3600);
        var mins = Math.floor((seconds % 3600) / 60);
        var secs = Math.floor(seconds % 60);
        if (hrs > 0) {
            return hrs + ':' + (mins < 10 ? '0' : '') + mins + ':' + (secs < 10 ? '0' : '') + secs;
        }
        return mins + ':' + (secs < 10 ? '0' : '') + secs;
    }

    function updateUptime() {
        if (!liveStartTime || !uptimeEl) return;
        var elapsed = (Date.now() - liveStartTime) / 1000;
        uptimeEl.textContent = formatUptime(elapsed);
    }

    // ==================== Username Color ====================
    function getUserColorClass(username) {
        var hash = 0;
        for (var i = 0; i < username.length; i++) {
            hash = ((hash << 5) - hash) + username.charCodeAt(i);
            hash = hash & hash;
        }
        return 'color-' + (Math.abs(hash) % 8);
    }

    // ==================== HLS Playback ====================
    function initHLS() {
        destroyHLS();

        if (typeof Hls !== 'undefined' && Hls.isSupported()) {
            hls = new Hls({
                enableWorker: true,
                lowLatencyMode: true,
                liveSyncDurationCount: 1,
                liveMaxLatencyDurationCount: 3,
                liveDurationInfinity: true,
                backBufferLength: 90,
                startPosition: -1
            });
            hls.loadSource('/hls/stream.m3u8');
            hls.attachMedia(video);
            var seekedToLive = false;
            hls.on(Hls.Events.LEVEL_LOADED, function (event, data) {
                if (!seekedToLive && data.details.live && hls.liveSyncPosition) {
                    video.currentTime = hls.liveSyncPosition;
                    seekedToLive = true;
                }
            });
            hls.on(Hls.Events.MANIFEST_PARSED, function () {
                video.play().catch(function () {});
            });
            hls.on(Hls.Events.ERROR, function (event, data) {
                if (data.fatal) {
                    if (data.type === Hls.ErrorTypes.NETWORK_ERROR) {
                        hls.startLoad();
                    } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) {
                        hls.recoverMediaError();
                    } else {
                        destroyHLS();
                    }
                }
            });
        } else if (video.canPlayType('application/vnd.apple.mpegurl')) {
            // Safari native HLS
            video.src = '/hls/stream.m3u8';
            video.addEventListener('loadedmetadata', function () {
                // Safari live streams report Infinity duration; seekable gives the live edge.
                if (video.seekable.length > 0) {
                    video.currentTime = video.seekable.end(video.seekable.length - 1);
                }
                video.play().catch(function () {});
            });
        }
    }

    function destroyHLS() {
        if (hls) {
            hls.destroy();
            hls = null;
        }
        video.removeAttribute('src');
        video.load();
    }

    // ==================== Stream Status ====================
    function setLiveState(status) {
        var wasLive = isLive;
        isLive = status.live;

        if (isLive) {
            offlineOverlay.style.display = 'none';
            videoOverlay.style.display = '';
            liveBadge.classList.remove('hidden');

            if (!wasLive) {
                liveStartTime = Date.now();
                initHLS();
                if (uptimeInterval) clearInterval(uptimeInterval);
                uptimeInterval = setInterval(updateUptime, 1000);
                showToast('Stream is live!', 'success');
            }

            if (status.streamer) {
                streamerName.textContent = status.streamer;
            }
        } else {
            offlineOverlay.style.display = '';
            videoOverlay.style.display = 'none';

            if (wasLive) {
                destroyHLS();
                liveStartTime = null;
                if (uptimeInterval) {
                    clearInterval(uptimeInterval);
                    uptimeInterval = null;
                }
                if (uptimeEl) uptimeEl.textContent = '00:00';
                streamerName.textContent = '--';
                showToast('Stream has ended', 'error');
            }
        }

        // Update viewer counts
        var count = status.viewers || 0;
        if (overlayViewerCount) overlayViewerCount.textContent = count;
        if (viewerCount) viewerCount.textContent = count;
        if (chatUserCount) chatUserCount.textContent = count;
    }

    function pollStatus() {
        fetch('/api/status')
            .then(function (r) { return r.json(); })
            .then(function (status) {
                setLiveState(status);
            })
            .catch(function () {})
            .finally(function () {
                statusPollTimer = setTimeout(pollStatus, 3000);
            });
    }

    // ==================== Chat ====================
    function addChatMessage(data) {
        var div = document.createElement('div');

        if (data.type === 'system') {
            div.className = 'chat-msg system-msg';
            div.textContent = data.content;
        } else {
            div.className = 'chat-msg';

            var timestamp = document.createElement('span');
            timestamp.className = 'msg-timestamp';
            timestamp.textContent = formatTime(new Date());
            div.appendChild(timestamp);

            var user = document.createElement('span');
            user.className = 'msg-user ' + getUserColorClass(data.user || 'anon');
            user.textContent = data.user || 'anon';
            div.appendChild(user);

            var text = document.createElement('span');
            text.className = 'msg-text';
            text.textContent = ' ' + data.content;
            div.appendChild(text);
        }

        // Check auto-scroll before appending
        var atBottom = chatMessages.scrollHeight - chatMessages.scrollTop - chatMessages.clientHeight < 50;

        chatMessages.appendChild(div);

        // Limit chat history to 500 messages
        while (chatMessages.children.length > 500) {
            chatMessages.removeChild(chatMessages.firstChild);
        }

        if (atBottom || chatAutoScroll) {
            chatMessages.scrollTop = chatMessages.scrollHeight;
        }
    }

    function connectChat() {
        var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
        chatWs = new WebSocket(proto + '//' + location.host + '/ws/chat');

        chatWs.onopen = function () {
            chatReconnectDelay = 1000;
            addChatMessage({ type: 'system', content: 'Connected to chat' });
        };

        chatWs.onmessage = function (e) {
            try {
                var data = JSON.parse(e.data);

                if (data.type === 'history' && Array.isArray(data.messages)) {
                    data.messages.forEach(function (msg) {
                        addChatMessage(msg);
                    });
                    return;
                }

                addChatMessage(data);
            } catch (err) {
                // ignore malformed messages
            }
        };

        chatWs.onclose = function () {
            addChatMessage({ type: 'system', content: 'Disconnected from chat. Reconnecting...' });
            setTimeout(function () {
                chatReconnectDelay = Math.min(chatReconnectDelay * 2, 30000);
                connectChat();
            }, chatReconnectDelay);
        };

        chatWs.onerror = function () {
            // onclose will fire after this
        };
    }

    // Chat scroll detection
    chatMessages.addEventListener('scroll', function () {
        var atBottom = chatMessages.scrollHeight - chatMessages.scrollTop - chatMessages.clientHeight < 50;
        chatAutoScroll = atBottom;
    });

    // Chat form submission
    chatForm.addEventListener('submit', function (e) {
        e.preventDefault();
        var text = chatInput.value.trim();
        if (!text) return;
        if (chatWs && chatWs.readyState === WebSocket.OPEN) {
            chatWs.send(JSON.stringify({ content: text }));
            chatInput.value = '';
        }
    });

    // ==================== Initialize ====================
    pollStatus();
    connectChat();
})();
