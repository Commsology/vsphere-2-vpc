// Starts the interactive API reference. It reads the description v2vd serves, and sends calls with the
// browser's session cookie. A call that changes something also sends the session's CSRF token, as the web
// interface does, so the page cannot do anything the web interface could not.
(function () {
  var spec = '/api/v1/openapi.yaml';
  var csrf = '';

  function notice(text) {
    var n = document.getElementById('notice');
    n.textContent = text + ' ';
    var a = document.createElement('a');
    a.href = '/';
    a.textContent = 'Open the web interface';
    n.appendChild(a);
    n.hidden = false;
  }

  function start() {
    window.ui = SwaggerUIBundle({
      url: spec,
      dom_id: '#swagger-ui',
      deepLinking: true,
      presets: [SwaggerUIBundle.presets.apis],
      layout: 'BaseLayout',
      requestInterceptor: function (req) {
        req.credentials = 'same-origin';
        if (csrf && !/^(GET|HEAD|OPTIONS)$/i.test(req.method)) {
          req.headers['X-CSRF-Token'] = csrf;
        }
        return req;
      }
    });
  }

  fetch('/api/v1/session', { credentials: 'same-origin' })
    .then(function (r) {
      if (!r.ok) {
        notice('You are not signed in, or the session has ended. Sign in to the web interface, then reload this page.');
        return null;
      }
      return r.json().then(function (s) {
        csrf = s.csrf || '';
        start();
      });
    })
    .catch(function () {
      notice('v2vd did not answer.');
    });
})();
