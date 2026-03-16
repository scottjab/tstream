// tstream Viewer - WebRTC (WHEP) playback + Chat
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
    var streamTitleEl = document.getElementById('stream-title');
    var toastContainer = document.getElementById('toast-container');

    // ==================== State ====================
    var peerConnection = null;
    var whepResourceURL = null;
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

    // ==================== WebRTC (WHEP) Playback ====================
    function waitForICEGathering(pc) {
        return new Promise(function (resolve) {
            if (pc.iceGatheringState === 'complete') {
                resolve();
                return;
            }
            pc.addEventListener('icegatheringstatechange', function () {
                if (pc.iceGatheringState === 'complete') {
                    resolve();
                }
            });
        });
    }

    function initWHEP() {
        destroyWHEP();
        console.log('tstream: initWHEP starting');

        var pc = new RTCPeerConnection({});

        pc.ontrack = function (event) {
            console.log('tstream: received track:', event.track.kind, event.track.id,
                'streams:', event.streams.length,
                'readyState:', event.track.readyState,
                'muted:', event.track.muted);
            if (event.streams.length === 0) {
                console.warn('tstream: no streams in ontrack event, creating manual stream');
                if (!video.srcObject) {
                    video.srcObject = new MediaStream();
                }
                video.srcObject.addTrack(event.track);
            } else {
                video.srcObject = event.streams[0];
            }
            video.muted = true;
            video.play().then(function () {
                // Unmute after autoplay succeeds.
                video.muted = false;
            }).catch(function () {
                // Browser blocked autoplay; stay muted so video still plays.
                video.muted = true;
                video.play().catch(function () {});
            });
        };

        pc.onconnectionstatechange = function () {
            console.log('tstream: viewer connection state:', pc.connectionState);
            if (pc.connectionState === 'connected') {
                // Log WebRTC stats every 3 seconds to debug data flow.
                var statsInterval = setInterval(function () {
                    if (!peerConnection || peerConnection.connectionState !== 'connected') {
                        clearInterval(statsInterval);
                        return;
                    }
                    peerConnection.getStats().then(function (stats) {
                        stats.forEach(function (report) {
                            if (report.type === 'inbound-rtp' && report.kind === 'video') {
                                console.log('tstream: video stats: bytesReceived=' + report.bytesReceived +
                                    ' packetsReceived=' + report.packetsReceived +
                                    ' framesDecoded=' + report.framesDecoded +
                                    ' framesDropped=' + report.framesDropped +
                                    ' codecId=' + report.codecId +
                                    ' mimeType=' + report.mimeType +
                                    ' decoderImplementation=' + report.decoderImplementation);
                            }
                            if (report.type === 'codec') {
                                console.log('tstream: codec stats: id=' + report.id +
                                    ' mimeType=' + report.mimeType +
                                    ' payloadType=' + report.payloadType +
                                    ' sdpFmtpLine=' + report.sdpFmtpLine);
                            }
                        });
                    });
                }, 3000);
            }
            if (pc.connectionState === 'failed' || pc.connectionState === 'disconnected') {
                destroyWHEP();
            }
        };

        // Receive-only transceivers, preferring H264 for iOS/Safari compatibility.
        var videoTransceiver = pc.addTransceiver('video', { direction: 'recvonly' });
        pc.addTransceiver('audio', { direction: 'recvonly' });

        if (videoTransceiver.setCodecPreferences) {
            var allCodecs = RTCRtpReceiver.getCapabilities('video').codecs;
            var h264 = allCodecs.filter(function (c) { return c.mimeType === 'video/H264'; });
            var others = allCodecs.filter(function (c) { return c.mimeType !== 'video/H264'; });
            if (h264.length > 0) {
                videoTransceiver.setCodecPreferences(h264.concat(others));
            }
        }

        pc.createOffer().then(function (offer) {
            return pc.setLocalDescription(offer);
        }).then(function () {
            return waitForICEGathering(pc);
        }).then(function () {
            return fetch('/whep', {
                method: 'POST',
                headers: { 'Content-Type': 'application/sdp' },
                body: pc.localDescription.sdp
            });
        }).then(function (response) {
            if (response.status !== 201) {
                throw new Error('WHEP failed: ' + response.status);
            }
            whepResourceURL = response.headers.get('Location');
            return response.text();
        }).then(function (answerSDP) {
            console.log('tstream: WHEP answer SDP:\n' + answerSDP);
            return pc.setRemoteDescription({ type: 'answer', sdp: answerSDP });
        }).catch(function (err) {
            console.error('WHEP error:', err);
            destroyWHEP();
        });

        peerConnection = pc;
    }

    function destroyWHEP() {
        if (peerConnection) {
            peerConnection.close();
            peerConnection = null;
        }
        if (whepResourceURL) {
            fetch(whepResourceURL, { method: 'DELETE' }).catch(function () {});
            whepResourceURL = null;
        }
        video.srcObject = null;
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
                initWHEP();
                if (uptimeInterval) clearInterval(uptimeInterval);
                uptimeInterval = setInterval(updateUptime, 1000);
                showToast('Stream is live!', 'success');
            }

            if (status.streamer) {
                streamerName.textContent = status.streamer.display_name || status.streamer.login_name;
            }
            if (streamTitleEl) {
                streamTitleEl.textContent = status.title || '';
            }
        } else {
            offlineOverlay.style.display = '';
            videoOverlay.style.display = 'none';

            if (wasLive) {
                destroyWHEP();
                liveStartTime = null;
                if (uptimeInterval) {
                    clearInterval(uptimeInterval);
                    uptimeInterval = null;
                }
                if (uptimeEl) uptimeEl.textContent = '00:00';
                streamerName.textContent = '--';
                if (streamTitleEl) streamTitleEl.textContent = '';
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
                console.log('tstream: status poll:', JSON.stringify(status));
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
            if (data.user) {
                var sysUser = document.createElement('em');
                sysUser.textContent = data.user;
                div.appendChild(sysUser);
                div.appendChild(document.createTextNode(' ' + data.content));
            } else {
                div.textContent = data.content;
            }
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

    // ==================== Emoji Picker ====================
    var emojiToggle = document.getElementById('emoji-toggle');
    var emojiPicker = document.getElementById('emoji-picker');

    // Emoji categories with Unicode codepoint ranges.
    var emojiCategories = [
        { icon: '😀', name: 'Smileys', ranges: [[0x1F600, 0x1F64F]] },
        { icon: '👋', name: 'People', ranges: [[0x1F440, 0x1F4A0], [0x1F90C, 0x1F9FF]] },
        { icon: '🐶', name: 'Animals', ranges: [[0x1F400, 0x1F43F]] },
        { icon: '🍎', name: 'Food', ranges: [[0x1F345, 0x1F37F]] },
        { icon: '🚀', name: 'Travel', ranges: [[0x1F680, 0x1F6C5]] },
        { icon: '⚽', name: 'Activities', ranges: [[0x1F3A0, 0x1F3FF]] },
        { icon: '❤️', name: 'Symbols', ranges: [[0x2600, 0x27BF], [0x1F300, 0x1F320]] },
        { icon: '🏁', name: 'Flags', codes: (
            'AC AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ ' +
            'BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ ' +
            'CA CC CD CF CG CH CI CK CL CM CN CO CP CR CU CV CW CX CY CZ ' +
            'DE DG DJ DK DM DO DZ EA EC EE EG EH ER ES ET EU ' +
            'FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY ' +
            'HK HM HN HR HT HU IC ID IE IL IM IN IO IQ IR IS IT JE JM JO JP ' +
            'KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY ' +
            'MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ ' +
            'NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY ' +
            'QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ ' +
            'TA TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ ' +
            'UA UG UM UN US UY UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW'
        ).split(' ')}
    ];

    function isRenderable(cp) {
        // Quick test: create a string and check it doesn't render as a tofu box.
        // We rely on the browser to handle unsupported codepoints gracefully.
        var s = String.fromCodePoint(cp);
        return s.length > 0 && s !== '\uFFFD';
    }

    (function buildPicker() {
        var tabBar = document.createElement('div');
        tabBar.className = 'emoji-tabs';
        var grid = document.createElement('div');
        grid.className = 'emoji-grid';
        emojiPicker.appendChild(tabBar);
        emojiPicker.appendChild(grid);

        function addEmoji(em) {
            var span = document.createElement('span');
            span.className = 'emoji-item';
            span.textContent = em;
            span.addEventListener('click', (function (e) {
                return function () {
                    chatInput.value += e;
                    chatInput.focus();
                };
            })(em));
            grid.appendChild(span);
        }

        function showCategory(idx) {
            grid.innerHTML = '';
            var cat = emojiCategories[idx];
            if (cat.codes) {
                cat.codes.forEach(function (code) {
                    var flag = String.fromCodePoint(
                        0x1F1E6 + code.charCodeAt(0) - 65,
                        0x1F1E6 + code.charCodeAt(1) - 65
                    );
                    addEmoji(flag);
                });
            } else {
                cat.ranges.forEach(function (range) {
                    for (var cp = range[0]; cp <= range[1]; cp++) {
                        if (!isRenderable(cp)) continue;
                        addEmoji(String.fromCodePoint(cp));
                    }
                });
            }
            // Update active tab.
            var tabs = tabBar.querySelectorAll('.emoji-tab');
            for (var i = 0; i < tabs.length; i++) {
                tabs[i].className = 'emoji-tab' + (i === idx ? ' active' : '');
            }
        }

        emojiCategories.forEach(function (cat, idx) {
            var tab = document.createElement('button');
            tab.type = 'button';
            tab.className = 'emoji-tab' + (idx === 0 ? ' active' : '');
            tab.textContent = cat.icon;
            tab.title = cat.name;
            tab.addEventListener('click', function (e) {
                e.stopPropagation();
                showCategory(idx);
            });
            tabBar.appendChild(tab);
        });

        showCategory(0);
    })();

    emojiToggle.addEventListener('click', function (e) {
        e.stopPropagation();
        emojiPicker.classList.toggle('hidden');
    });

    document.addEventListener('click', function (e) {
        if (!emojiPicker.contains(e.target) && e.target !== emojiToggle) {
            emojiPicker.classList.add('hidden');
        }
    });

    // ==================== Initialize ====================
    pollStatus();
    connectChat();
})();
