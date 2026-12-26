// Runs on the runtime's connect page, after "meta" is set to the app's settings.
let answer = null;
let code = "";
let started = false;

const finishWhenBothAreHere = () => {
  if (answer && code) connect.finish({ ...answer, code });
};

window.addEventListener("message", (event) => {
  let host;
  try {
    host = new URL(event.origin).hostname;
  } catch {
    return;
  }
  if (host !== "facebook.com" && !host.endsWith(".facebook.com")) return;
  let message;
  try {
    message = JSON.parse(event.data);
  } catch {
    return;
  }
  if (!started || message?.type !== "WA_EMBEDDED_SIGNUP") return;
  const data = message.data ?? {};
  if (message.event === "ERROR") {
    started = false;
    return connect.fail(data.error_message ?? "");
  }
  if (!String(message.event).startsWith("FINISH")) return;
  answer = {
    waba_id: String(data.waba_id ?? data.messaging_account_ids?.[0] ?? ""),
    phone_number_id: String(data.phone_number_id ?? ""),
    in_app: message.event === "FINISH_WHATSAPP_BUSINESS_APP_ONBOARDING" || data.is_on_biz_app === true,
  };
  finishWhenBothAreHere();
});

window.fbAsyncInit = () => {
  FB.init({ appId: meta.app, autoLogAppEvents: false, xfbml: false, version: meta.version });
  connect.ready();
};

const sdk = document.createElement("script");
sdk.src = "https://connect.facebook.net/en_US/sdk.js";
sdk.async = true;
sdk.crossOrigin = "anonymous";
sdk.onerror = () => connect.fail("");
document.head.append(sdk);
connect.wait();

connect.start = () => {
  answer = null;
  code = "";
  started = true;
  FB.login(
    (response) => {
      if (!started) return;
      code = response?.authResponse?.code ?? "";
      if (!code) return connect.cancel();
      finishWhenBothAreHere();
    },
    {
      config_id: meta.config,
      response_type: "code",
      override_default_response_type: true,
      extras: { version: "v5" },
    },
  );
};
