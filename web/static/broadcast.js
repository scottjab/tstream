// tstream Broadcaster - Media capture, streaming, and chat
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
    var toastContainer = document.getElementById('toast-container');

    // ==================== State ====================
    var mediaStream = null;
    var mediaRecorder = null;
    var broadcastWs = null;
    var chatWs = null;
    var chatReconnectDelay = 1000;
    var chatAutoScroll = true;
    var sourceMode = 'camera'; // 'camera' or 'screen'
    var isStreaming = false;
    var keyShown = false;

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

            devices.forEach(function (device) {
                var option = document.createElement('option');
                option.value = device.deviceId;

                if (device.kind === 'videoinput') {
                    option.textContent = device.label || ('Camera ' + (cameraSelect.options.length));
                    cameraSelect.appendChild(option);
                } else if (device.kind === 'audioinput') {
                    option.textContent = device.label || ('Microphone ' + (micSelect.options.length));
                    micSelect.appendChild(option);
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
            navigator.mediaDevices.getDisplayMedia({ video: true, audio: true })
                .then(function (stream) {
                    mediaStream = stream;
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

    // ==================== Streaming ====================
    function getMimeType() {
        var types = [
            'video/webm;codecs=vp8,opus',
            'video/webm;codecs=vp9,opus',
            'video/webm;codecs=vp8',
            'video/webm;codecs=h264,opus',
            'video/webm'
        ];
        for (var i = 0; i < types.length; i++) {
            if (MediaRecorder.isTypeSupported(types[i])) {
                return types[i];
            }
        }
        return '';
    }

    startBtn.addEventListener('click', function () {
        if (isStreaming) return;

        if (!mediaStream) {
            showToast('No media source selected', 'error');
            return;
        }

        var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
        broadcastWs = new WebSocket(proto + '//' + location.host + '/ws/broadcast');
        broadcastWs.binaryType = 'arraybuffer';

        setStatus('Connecting...', false);
        startBtn.disabled = true;

        broadcastWs.onopen = function () {
            var mimeType = getMimeType();
            var options = {};
            if (mimeType) {
                options.mimeType = mimeType;
            }

            try {
                mediaRecorder = new MediaRecorder(mediaStream, options);
            } catch (err) {
                showToast('MediaRecorder error: ' + err.message, 'error');
                setStatus('Error', false);
                startBtn.disabled = false;
                broadcastWs.close();
                return;
            }

            mediaRecorder.ondataavailable = function (e) {
                if (e.data.size > 0 && broadcastWs && broadcastWs.readyState === WebSocket.OPEN) {
                    broadcastWs.send(e.data);
                }
            };

            mediaRecorder.onerror = function () {
                showToast('Recording error', 'error');
                stopStreaming();
            };

            mediaRecorder.start(1000);
            isStreaming = true;
            setStatus('LIVE', true);
            startBtn.disabled = true;
            stopBtn.disabled = false;
            sourceCameraBtn.disabled = true;
            sourceScreenBtn.disabled = true;
            showToast('You are now live!', 'success');
        };

        broadcastWs.onclose = function () {
            if (isStreaming) {
                stopStreaming();
            } else {
                setStatus('Disconnected', false);
                startBtn.disabled = false;
            }
        };

        broadcastWs.onerror = function () {
            showToast('Connection error', 'error');
        };
    });

    stopBtn.addEventListener('click', function () {
        stopStreaming();
    });

    function stopStreaming() {
        isStreaming = false;

        if (mediaRecorder && mediaRecorder.state !== 'inactive') {
            mediaRecorder.stop();
        }
        mediaRecorder = null;

        if (broadcastWs && broadcastWs.readyState === WebSocket.OPEN) {
            broadcastWs.close();
        }
        broadcastWs = null;

        setStatus('Stopped', false);
        startBtn.disabled = false;
        stopBtn.disabled = true;
        sourceCameraBtn.disabled = false;
        sourceScreenBtn.disabled = false;

        showToast('Stream ended', 'error');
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
        copyToClipboard('stream');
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

    // ==================== Initialize ====================
    connectChat();
    pollStatus();
})();
