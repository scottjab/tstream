// tstream Broadcaster - WebRTC (WHIP) + Chat
(function () {
    'use strict';

    // ==================== DOM Elements ====================
    var preview = document.getElementById('preview');
    var startBtn = document.getElementById('start-btn');
    var stopBtn = document.getElementById('stop-btn');
    var statusEl = document.getElementById('broadcast-status');
    var sourceCameraBtn = document.getElementById('source-camera');
    var sourceScreenBtn = document.getElementById('source-screen');
    var cameraSelect = document.getElementById('camera-select');
    var micSelect = document.getElementById('mic-select');
    var deviceSelectors = document.getElementById('device-selectors');
    var copyUrlBtn = document.getElementById('copy-url');
    var copyKeyBtn = document.getElementById('copy-key');
    var toggleKeyBtn = document.getElementById('toggle-key');
    var keyHidden = document.getElementById('key-hidden');
    var keyVisible = document.getElementById('key-visible');
    var chatMessages = document.getElementById('chat-messages');
    var chatForm = document.getElementById('chat-form');
    var chatInput = document.getElementById('chat-input');
    var chatUserCount = document.getElementById('chat-user-count');
    var streamTitleInput = document.getElementById('stream-title');
    var toastContainer = document.getElementById('toast-container');
    var screenAudioOptions = document.getElementById('screen-audio-options');
    var screenMicSelect = document.getElementById('screen-mic-select');
    var qualitySelect = document.getElementById('quality-select');

    // ==================== State ====================
    var mediaStream = null;      // original capture (used for preview)
    var broadcastStream = null;  // stream sent to WebRTC (may be canvas-processed)
    var canvasEl = null;
    var canvasCtx = null;
    var canvasVideo = null;
    var canvasRAF = null;
    var peerConnection = null;
    var whipResourceURL = null;
    var chatWs = null;
    var chatReconnectDelay = 1000;
    var chatAutoScroll = true;
    var sourceMode = 'camera'; // 'camera' or 'screen'
    var isStreaming = false;
    var keyShown = false;
    var micStream = null; // microphone stream for screen share mode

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

    // ==================== Username Color ====================
    function getUserColorClass(username) {
        var hash = 0;
        for (var i = 0; i < username.length; i++) {
            hash = ((hash << 5) - hash) + username.charCodeAt(i);
            hash = hash & hash;
        }
        return 'color-' + (Math.abs(hash) % 8);
    }

    // ==================== Status Display ====================
    function setStatus(text, isLive) {
        statusEl.textContent = text;
        if (isLive) {
            statusEl.classList.add('live');
        } else {
            statusEl.classList.remove('live');
        }
    }

    // ==================== Device Enumeration ====================
    function enumerateDevices() {
        if (!navigator.mediaDevices || !navigator.mediaDevices.enumerateDevices) return;

        navigator.mediaDevices.enumerateDevices().then(function (devices) {
            cameraSelect.innerHTML = '<option value="">Default camera</option>';
            micSelect.innerHTML = '<option value="">Default microphone</option>';
            screenMicSelect.innerHTML = '<option value="">None</option>';

            devices.forEach(function (device) {
                var option = document.createElement('option');
                option.value = device.deviceId;

                if (device.kind === 'videoinput') {
                    option.textContent = device.label || ('Camera ' + (cameraSelect.options.length));
                    cameraSelect.appendChild(option);
                } else if (device.kind === 'audioinput') {
                    option.textContent = device.label || ('Microphone ' + (micSelect.options.length));
                    micSelect.appendChild(option);
                    // Also add to the screen share mic dropdown.
                    var option2 = option.cloneNode(true);
                    screenMicSelect.appendChild(option2);
                }
            });
        }).catch(function () {});
    }

    // Request initial permissions to get device labels
    navigator.mediaDevices.getUserMedia({ audio: true, video: true })
        .then(function (stream) {
            stream.getTracks().forEach(function (t) { t.stop(); });
            enumerateDevices();
        })
        .catch(function () {
            enumerateDevices();
        });

    // ==================== Source Selection ====================
    sourceCameraBtn.addEventListener('click', function () {
        if (isStreaming) return;
        sourceMode = 'camera';
        sourceCameraBtn.classList.add('active');
        sourceScreenBtn.classList.remove('active');
        deviceSelectors.classList.remove('hidden');
        screenAudioOptions.classList.add('hidden');
        preview.classList.add('mirror');
        stopPreview();
        startPreview();
    });

    sourceScreenBtn.addEventListener('click', function () {
        if (isStreaming) return;
        sourceMode = 'screen';
        sourceScreenBtn.classList.add('active');
        sourceCameraBtn.classList.remove('active');
        deviceSelectors.classList.add('hidden');
        screenAudioOptions.classList.remove('hidden');
        preview.classList.remove('mirror');
        stopPreview();
        startPreview();
    });

    // Device change handlers
    cameraSelect.addEventListener('change', function () {
        if (!isStreaming && sourceMode === 'camera') {
            stopPreview();
            startPreview();
        }
    });

    micSelect.addEventListener('change', function () {
        if (!isStreaming && sourceMode === 'camera') {
            stopPreview();
            startPreview();
        }
    });

    // ==================== Preview ====================
    function startPreview() {
        if (sourceMode === 'camera') {
            var constraints = {
                video: cameraSelect.value ? { deviceId: { exact: cameraSelect.value } } : true,
                audio: micSelect.value ? { deviceId: { exact: micSelect.value } } : true
            };
            navigator.mediaDevices.getUserMedia(constraints)
                .then(function (stream) {
                    mediaStream = stream;
                    preview.srcObject = stream;
                })
                .catch(function (err) {
                    showToast('Camera access error: ' + err.message, 'error');
                });
        } else {
            navigator.mediaDevices.getDisplayMedia({
                video: { width: { ideal: 1920 }, height: { ideal: 1080 }, frameRate: { ideal: 30 } },
                audio: true
            })
                .then(function (stream) {
                    mediaStream = stream;
                    // Hint the encoder that this is screen content (sharp edges, text).
                    stream.getVideoTracks().forEach(function (t) { t.contentHint = 'detail'; });
                    preview.srcObject = stream;
                    // Handle user stopping screen share via browser UI
                    stream.getVideoTracks()[0].addEventListener('ended', function () {
                        if (isStreaming) {
                            stopStreaming();
                        } else {
                            stopPreview();
                        }
                    });
                })
                .catch(function (err) {
                    showToast('Screen share error: ' + err.message, 'error');
                    // Revert to camera mode
                    sourceMode = 'camera';
                    sourceCameraBtn.classList.add('active');
                    sourceScreenBtn.classList.remove('active');
                    deviceSelectors.classList.remove('hidden');
                    preview.classList.add('mirror');
                });
        }
    }

    function stopPreview() {
        if (mediaStream) {
            mediaStream.getTracks().forEach(function (t) { t.stop(); });
            mediaStream = null;
        }
        preview.srcObject = null;
    }

    // Start initial preview
    startPreview();

    // ==================== Canvas H264 Re-encode ====================
    // Chrome can't H264-encode direct screen capture DMA buffers, but can
    // encode canvas content. Drawing screen frames to a hidden canvas and
    // capturing that stream lets WebRTC use its H264 encoder.
    //
    // Uses setInterval instead of requestAnimationFrame so that drawing
    // continues even when the broadcaster tab is in the background.
    var canvasInterval = null;

    function createCanvasStream(srcStream) {
        return new Promise(function (resolve) {
            var srcTrack = srcStream.getVideoTracks()[0];
            var settings = srcTrack.getSettings();
            var w = settings.width || 1920;
            var h = settings.height || 1080;
            var fps = settings.frameRate || 30;

            canvasEl = document.createElement('canvas');
            canvasEl.width = w;
            canvasEl.height = h;
            canvasCtx = canvasEl.getContext('2d');

            canvasVideo = document.createElement('video');
            canvasVideo.srcObject = new MediaStream([srcTrack]);
            canvasVideo.muted = true;
            canvasVideo.playsInline = true;

            function startDrawLoop() {
                // Start capturing BEFORE drawing so the first frame is captured.
                var canvasStream = canvasEl.captureStream(fps);

                canvasInterval = setInterval(function () {
                    if (srcTrack.readyState === 'ended') {
                        clearInterval(canvasInterval);
                        canvasInterval = null;
                        return;
                    }
                    canvasCtx.drawImage(canvasVideo, 0, 0, w, h);
                }, Math.round(1000 / fps));

                // Draw one frame immediately.
                canvasCtx.drawImage(canvasVideo, 0, 0, w, h);

                // Carry over audio tracks from the original stream.
                srcStream.getAudioTracks().forEach(function (t) {
                    canvasStream.addTrack(t);
                });

                console.log('tstream: canvas stream ready (' + w + 'x' + h + ' @ ' + fps + 'fps)');
                resolve(canvasStream);
            }

            // Wait until the video has actual frame data before drawing.
            canvasVideo.addEventListener('playing', function () {
                startDrawLoop();
            }, { once: true });

            canvasVideo.play().catch(function (err) {
                console.error('canvas video play failed:', err);
                // Fall back to raw stream if canvas approach fails.
                resolve(srcStream);
            });
        });
    }

    function destroyCanvasStream() {
        if (canvasInterval) {
            clearInterval(canvasInterval);
            canvasInterval = null;
        }
        if (canvasRAF) {
            cancelAnimationFrame(canvasRAF);
            canvasRAF = null;
        }
        if (canvasVideo) {
            canvasVideo.pause();
            canvasVideo.srcObject = null;
            canvasVideo = null;
        }
        canvasEl = null;
        canvasCtx = null;
        if (broadcastStream && broadcastStream !== mediaStream) {
            broadcastStream = null;
        }
    }

    // ==================== WebRTC (WHIP) Streaming ====================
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

    startBtn.addEventListener('click', function () {
        if (isStreaming) return;

        if (!mediaStream) {
            showToast('No media source selected', 'error');
            return;
        }

        setStatus('Connecting...', false);
        startBtn.disabled = true;

        // If screen sharing with a mic selected, capture mic and add its audio track.
        if (sourceMode === 'screen' && screenMicSelect.value) {
            var micConstraints = { audio: { deviceId: { exact: screenMicSelect.value } } };
            navigator.mediaDevices.getUserMedia(micConstraints)
                .then(function (mic) {
                    micStream = mic;
                    broadcastStream = new MediaStream();
                    // Add video from screen capture.
                    mediaStream.getVideoTracks().forEach(function (t) { broadcastStream.addTrack(t); });
                    // Add mic audio (instead of or in addition to system audio).
                    mic.getAudioTracks().forEach(function (t) { broadcastStream.addTrack(t); });
                    startWHIP();
                })
                .catch(function (err) {
                    showToast('Microphone error: ' + err.message, 'error');
                    startBtn.disabled = false;
                    setStatus('Ready', false);
                });
            return;
        }

        broadcastStream = mediaStream;
        startWHIP();
    });

    function startWHIP() {
        var pc = new RTCPeerConnection({});

        // Add all tracks from the broadcast stream.
        // Video uses simulcast (3 spatial layers) so the SFU can pick the
        // best quality per viewer. Simulcast requires VP8/VP9, so we skip
        // H264 codec preferences here — the server transcodes only for RTMP.
        broadcastStream.getTracks().forEach(function (track) {
            if (track.kind === 'video') {
                if (sourceMode === 'screen') {
                    // Screen share: use simulcast (VP8) so the SFU can offer
                    // multiple quality layers to viewers.
                    var transceiver = pc.addTransceiver(track, {
                        streams: [broadcastStream],
                        sendEncodings: [
                            { rid: 'h', maxBitrate: 15000000 },
                            { rid: 'm', maxBitrate: 6000000, scaleResolutionDownBy: 1.5 },
                            { rid: 'l', maxBitrate: 2500000, scaleResolutionDownBy: 2.25 }
                        ]
                    });
                    var params = transceiver.sender.getParameters();
                    params.degradationPreference = 'maintain-resolution';
                    transceiver.sender.setParameters(params);
                } else {
                    // Camera: send a single H264 track so the server can
                    // forward it directly without transcoding.
                    var transceiver = pc.addTransceiver(track, {
                        streams: [broadcastStream],
                        sendEncodings: [{ maxBitrate: 15000000 }]
                    });
                    // Prefer H264 so the browser encodes it natively.
                    var codecs = RTCRtpSender.getCapabilities('video').codecs;
                    var h264Codecs = codecs.filter(function (c) {
                        return c.mimeType === 'video/H264';
                    });
                    if (h264Codecs.length > 0) {
                        // Put H264 first, then the rest as fallback.
                        var otherCodecs = codecs.filter(function (c) {
                            return c.mimeType !== 'video/H264';
                        });
                        transceiver.setCodecPreferences(h264Codecs.concat(otherCodecs));
                    }
                }
            } else {
                pc.addTrack(track, broadcastStream);
            }
        });

        pc.onconnectionstatechange = function () {
            if (pc.connectionState === 'failed' || pc.connectionState === 'disconnected') {
                if (isStreaming) {
                    stopStreaming();
                }
            }
        };

        pc.createOffer().then(function (offer) {
            return pc.setLocalDescription(offer);
        }).then(function () {
            return waitForICEGathering(pc);
        }).then(function () {
            return fetch('/whip', {
                method: 'POST',
                headers: { 'Content-Type': 'application/sdp' },
                body: pc.localDescription.sdp
            });
        }).then(function (response) {
            if (response.status !== 201) {
                return response.text().then(function (text) {
                    throw new Error(text || 'WHIP failed');
                });
            }
            whipResourceURL = response.headers.get('Location');
            return response.text();
        }).then(function (answerSDP) {
            return pc.setRemoteDescription({ type: 'answer', sdp: answerSDP });
        }).then(function () {
            peerConnection = pc;
            isStreaming = true;
            setStatus('LIVE', true);

            // Log negotiated codecs for debugging.
            pc.getTransceivers().forEach(function (t) {
                if (t.sender && t.sender.track) {
                    var params = t.sender.getParameters();
                    var codecInfo = params.codecs && params.codecs.length > 0 ? params.codecs[0].mimeType : 'unknown';
                    console.log('tstream: sending ' + t.sender.track.kind + ' as ' + codecInfo);
                }
            });
            startBtn.disabled = true;
            stopBtn.disabled = false;
            sourceCameraBtn.disabled = true;
            sourceScreenBtn.disabled = true;

            // Send stream title.
            var title = streamTitleInput ? streamTitleInput.value.trim() : '';
            if (title) {
                fetch('/api/title', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ title: title })
                }).catch(function () {});
            }

            showToast('You are now live!', 'success');
        }).catch(function (err) {
            showToast('Connection error: ' + err.message, 'error');
            setStatus('Error', false);
            startBtn.disabled = false;
            pc.close();
        });
    }

    stopBtn.addEventListener('click', function () {
        stopStreaming();
    });

    function stopStreaming() {
        isStreaming = false;

        destroyCanvasStream();

        if (micStream) {
            micStream.getTracks().forEach(function (t) { t.stop(); });
            micStream = null;
        }

        if (peerConnection) {
            peerConnection.close();
            peerConnection = null;
        }

        if (whipResourceURL) {
            fetch(whipResourceURL, { method: 'DELETE' }).catch(function () {});
            whipResourceURL = null;
        }

        setStatus('Stopped', false);
        startBtn.disabled = false;
        stopBtn.disabled = true;
        sourceCameraBtn.disabled = false;
        sourceScreenBtn.disabled = false;

        showToast('Stream ended', 'error');
    }

    // ==================== Title Update ====================
    if (streamTitleInput) {
        var titleTimeout = null;
        streamTitleInput.addEventListener('input', function () {
            if (!isStreaming) return;
            clearTimeout(titleTimeout);
            titleTimeout = setTimeout(function () {
                fetch('/api/title', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ title: streamTitleInput.value.trim() })
                }).catch(function () {});
            }, 500);
        });
    }

    // ==================== Quality Preset ====================
    // Fetch current quality on load and sync the dropdown.
    fetch('/api/quality')
        .then(function (r) { return r.json(); })
        .then(function (data) {
            if (data.current && qualitySelect) {
                qualitySelect.value = data.current;
            }
        })
        .catch(function () {});

    if (qualitySelect) {
        qualitySelect.addEventListener('change', function () {
            fetch('/api/quality', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ quality: qualitySelect.value })
            }).then(function (r) {
                if (r.ok) {
                    showToast('Quality set to ' + qualitySelect.options[qualitySelect.selectedIndex].text, 'success');
                } else {
                    showToast('Failed to set quality', 'error');
                }
            }).catch(function () {
                showToast('Failed to set quality', 'error');
            });
        });
    }

    // ==================== Copy to Clipboard ====================
    function copyToClipboard(text) {
        if (navigator.clipboard && navigator.clipboard.writeText) {
            navigator.clipboard.writeText(text).then(function () {
                showToast('Copied to clipboard', 'success');
            }).catch(function () {
                fallbackCopy(text);
            });
        } else {
            fallbackCopy(text);
        }
    }

    function fallbackCopy(text) {
        var textarea = document.createElement('textarea');
        textarea.value = text;
        textarea.style.position = 'fixed';
        textarea.style.opacity = '0';
        document.body.appendChild(textarea);
        textarea.select();
        try {
            document.execCommand('copy');
            showToast('Copied to clipboard', 'success');
        } catch (e) {
            showToast('Failed to copy', 'error');
        }
        document.body.removeChild(textarea);
    }

    copyUrlBtn.addEventListener('click', function () {
        var urlEl = document.getElementById('rtmp-url');
        copyToClipboard(urlEl.textContent);
    });

    copyKeyBtn.addEventListener('click', function () {
        copyToClipboard(keyVisible.textContent);
    });

    // Toggle stream key visibility
    toggleKeyBtn.addEventListener('click', function () {
        keyShown = !keyShown;
        if (keyShown) {
            keyHidden.classList.add('hidden');
            keyVisible.classList.remove('hidden');
        } else {
            keyHidden.classList.remove('hidden');
            keyVisible.classList.add('hidden');
        }
    });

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

        var atBottom = chatMessages.scrollHeight - chatMessages.scrollTop - chatMessages.clientHeight < 50;

        chatMessages.appendChild(div);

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

        chatWs.onerror = function () {};
    }

    chatMessages.addEventListener('scroll', function () {
        var atBottom = chatMessages.scrollHeight - chatMessages.scrollTop - chatMessages.clientHeight < 50;
        chatAutoScroll = atBottom;
    });

    chatForm.addEventListener('submit', function (e) {
        e.preventDefault();
        var text = chatInput.value.trim();
        if (!text) return;
        if (chatWs && chatWs.readyState === WebSocket.OPEN) {
            chatWs.send(JSON.stringify({ content: text }));
            chatInput.value = '';
        }
    });

    // Poll status for viewer count
    function pollStatus() {
        fetch('/api/status')
            .then(function (r) { return r.json(); })
            .then(function (status) {
                var count = status.viewers || 0;
                if (chatUserCount) chatUserCount.textContent = count;
            })
            .catch(function () {});
        setTimeout(pollStatus, 5000);
    }

    // ==================== Emoji Picker ====================
    var emojiToggle = document.getElementById('emoji-toggle');
    var emojiPicker = document.getElementById('emoji-picker');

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
    connectChat();
    pollStatus();
})();
