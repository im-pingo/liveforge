/* === First-login onboarding === */
var onboardingStorageKey = "liveforge.console.onboarding.dismissed";

function onboardingDismissed() {
  try { return localStorage.getItem(onboardingStorageKey) === "1"; } catch (_) { return false; }
}

function onboardingPushCommand() {
  var host = location.hostname || "localhost";
  if (host.indexOf(":") >= 0 && host.charAt(0) !== "[") host = "[" + host + "]";
  return "ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 -c:v libx264 -preset veryfast -tune zerolatency -g 50 -c:a aac -f flv rtmp://" + host + ":1935/live/demo";
}

function initializeOnboarding() {
  var section = document.getElementById("onboarding");
  if (!section) return;
  var command = document.getElementById("onboarding-push-command");
  if (command) command.textContent = onboardingPushCommand();
  var dismiss = document.getElementById("onboarding-dismiss");
  if (dismiss) dismiss.addEventListener("click", function() {
    try { localStorage.setItem(onboardingStorageKey, "1"); } catch (_) {}
    section.hidden = true;
  });
  var copy = document.getElementById("onboarding-copy");
  if (copy) copy.addEventListener("click", function() {
    var text = command ? command.textContent : "";
    if (!navigator.clipboard || !navigator.clipboard.writeText) return;
    navigator.clipboard.writeText(text).then(function() {
      copy.textContent = "Copied";
      setTimeout(function() { copy.textContent = "Copy command"; }, 1500);
    }, function() {});
  });
}

function updateOnboarding(visible) {
  var section = document.getElementById("onboarding");
  if (!section) return;
  section.hidden = !visible || onboardingDismissed();
}
