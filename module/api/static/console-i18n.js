// Console localization runtime. English is the source language and the
// fallback: every visible string is authored in English in the console markup
// and scripts, and dictionaries registered by console-i18n.<lang>.js map those
// source strings to a target language. Unknown strings always render in
// English.

var CONSOLE_LANGUAGE_STORAGE_KEY = "liveforge.console.language";
var CONSOLE_DEFAULT_LANGUAGE = "en";
var CONSOLE_TRANSLATED_ATTRIBUTES = ["placeholder", "title", "aria-label"];
var CONSOLE_SKIPPED_TAGS = {
  SCRIPT: true,
  STYLE: true,
  CODE: true,
  PRE: true,
  TEXTAREA: true,
  NOSCRIPT: true
};

var consoleLanguageDictionaries = {
  en: {}
};
var consoleLanguageLabels = {
  en: "English"
};
var consoleLanguageReverse = {};
var consoleLanguageOriginalText = new WeakMap();
var consoleLanguageOriginalAttributes = new WeakMap();
var consoleLanguageObserver = null;

function consoleNormalizeText(value) {
  return String(value || "").replace(/\s+/g, " ").trim();
}

function consoleRegisterLanguage(code, dictionary, label) {
  if (!code || !dictionary || typeof dictionary !== "object") return;
  var normalized = {};
  var reverse = {};
  Object.keys(dictionary).forEach(function (key) {
    var source = consoleNormalizeText(key);
    var target = dictionary[key];
    if (!source || typeof target !== "string" || !target) return;
    normalized[source] = target;
    if (!reverse[target]) reverse[target] = source;
  });
  consoleLanguageDictionaries[code] = normalized;
  consoleLanguageReverse[code] = reverse;
  if (label) consoleLanguageLabels[code] = label;
}

function consoleStoredLanguage() {
  try {
    var stored = localStorage.getItem(CONSOLE_LANGUAGE_STORAGE_KEY);
    if (stored && consoleLanguageDictionaries[stored]) return stored;
  } catch (_) {}
  return "";
}

function consoleDetectLanguage() {
  try {
    var browser = String(navigator.language || "").toLowerCase();
    if (browser.indexOf("zh") === 0 && consoleLanguageDictionaries["zh-CN"]) return "zh-CN";
  } catch (_) {}
  return CONSOLE_DEFAULT_LANGUAGE;
}

function consoleLanguage() {
  var stored = consoleStoredLanguage();
  if (stored) return stored;
  return CONSOLE_DEFAULT_LANGUAGE;
}

function consoleLocale() {
  var code = consoleLanguage();
  return code === "en" ? "en-US" : code;
}

function consoleTranslateValue(value, code) {
  if (code === "en" || !code) return value;
  var dictionary = consoleLanguageDictionaries[code];
  if (!dictionary) return value;
  if (Object.prototype.hasOwnProperty.call(dictionary, value)) return dictionary[value];
  var normalized = consoleNormalizeText(value);
  if (normalized && Object.prototype.hasOwnProperty.call(dictionary, normalized)) {
    return dictionary[normalized];
  }
  return value;
}

// consoleText translates a dynamic label authored in English into the active
// console language. Unknown strings pass through unchanged.
function consoleText(value) {
  if (typeof value !== "string" || !value) return value;
  return consoleTranslateValue(value, consoleLanguage());
}

// consoleFormat translates a template and fills {name} placeholders.
function consoleFormat(template, variables) {
  var text = consoleText(template);
  if (!variables) return text;
  return text.replace(/\{([a-zA-Z0-9_]+)\}/g, function (match, name) {
    if (!Object.prototype.hasOwnProperty.call(variables, name)) return match;
    return String(variables[name]);
  });
}

function consoleFormatNumber(value, options) {
  var number = Number(value);
  if (!isFinite(number)) return String(value);
  try {
    return new Intl.NumberFormat(consoleLocale(), options || {}).format(number);
  } catch (_) {
    return String(number);
  }
}

function consoleFormatDateTime(value, options) {
  if (value === null || value === undefined || value === "") return "-";
  var date = value instanceof Date ? value : new Date(value);
  if (isNaN(date.getTime())) return String(value);
  try {
    return new Intl.DateTimeFormat(consoleLocale(), options || {
      year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", second: "2-digit"
    }).format(date);
  } catch (_) {
    return date.toLocaleString();
  }
}

function consoleTextNodeSkipped(node) {
  var parent = node.parentNode;
  while (parent && parent.nodeType === 1) {
    if (CONSOLE_SKIPPED_TAGS[parent.tagName]) return true;
    if (parent.hasAttribute && parent.hasAttribute("data-i18n-skip")) return true;
    parent = parent.parentNode;
  }
  return false;
}

function consoleOriginalOf(value) {
  var codes = Object.keys(consoleLanguageReverse);
  for (var i = 0; i < codes.length; i++) {
    var reverse = consoleLanguageReverse[codes[i]];
    if (reverse && Object.prototype.hasOwnProperty.call(reverse, value)) return reverse[value];
  }
  return null;
}

function consoleTranslateTextNode(node) {
  if (!node || node.nodeType !== 3) return;
  if (consoleTextNodeSkipped(node)) return;
  var code = consoleLanguage();
  var current = node.nodeValue;
  if (!current || !current.trim()) return;
  var stored = consoleLanguageOriginalText.get(node);
  var expected = stored === undefined ? null : consoleTranslateValue(stored, code);
  if (stored === undefined || (current !== stored && current !== expected)) {
    var recovered = consoleOriginalOf(current);
    stored = recovered !== null ? recovered : current;
    consoleLanguageOriginalText.set(node, stored);
  }
  var translated = consoleTranslateValue(stored, code);
  if (translated !== current) node.nodeValue = translated;
}

function consoleTranslateAttributes(element) {
  if (!element || element.nodeType !== 1) return;
  if (element.hasAttribute && element.hasAttribute("data-i18n-skip")) return;
  var code = consoleLanguage();
  var originals = consoleLanguageOriginalAttributes.get(element);
  if (!originals) {
    originals = {};
    consoleLanguageOriginalAttributes.set(element, originals);
  }
  for (var i = 0; i < CONSOLE_TRANSLATED_ATTRIBUTES.length; i++) {
    var attribute = CONSOLE_TRANSLATED_ATTRIBUTES[i];
    if (!element.hasAttribute(attribute)) continue;
    var current = element.getAttribute(attribute) || "";
    if (!current.trim()) continue;
    var stored = originals[attribute];
    var expected = stored === undefined ? null : consoleTranslateValue(stored, code);
    if (stored === undefined || (current !== stored && current !== expected)) {
      var recovered = consoleOriginalOf(current);
      stored = recovered !== null ? recovered : current;
      originals[attribute] = stored;
    }
    var translated = consoleTranslateValue(stored, code);
    if (translated !== current) element.setAttribute(attribute, translated);
  }
}

function consoleApplyLanguage(root) {
  var scope = root || document.body;
  if (!scope) return;
  if (scope.nodeType === 3) {
    consoleTranslateTextNode(scope);
    return;
  }
  if (scope.nodeType !== 1 && scope.nodeType !== 9) return;
  if (scope.nodeType === 1) consoleTranslateAttributes(scope);
  var walker = document.createTreeWalker(scope, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
  var node = walker.nextNode();
  while (node) {
    if (node.nodeType === 3) {
      consoleTranslateTextNode(node);
    } else {
      consoleTranslateAttributes(node);
    }
    node = walker.nextNode();
  }
}

function consoleObserveLanguage() {
  if (consoleLanguageObserver || typeof MutationObserver === "undefined" || !document.body) return;
  consoleLanguageObserver = new MutationObserver(function (mutations) {
    for (var i = 0; i < mutations.length; i++) {
      var mutation = mutations[i];
      if (mutation.type === "childList") {
        for (var j = 0; j < mutation.addedNodes.length; j++) {
          consoleApplyLanguage(mutation.addedNodes[j]);
        }
      } else if (mutation.type === "characterData") {
        consoleTranslateTextNode(mutation.target);
      } else if (mutation.type === "attributes") {
        consoleTranslateAttributes(mutation.target);
      }
    }
  });
  consoleLanguageObserver.observe(document.body, {
    childList: true,
    subtree: true,
    characterData: true,
    attributes: true,
    attributeFilter: CONSOLE_TRANSLATED_ATTRIBUTES
  });
}

function consoleSyncLanguageControls() {
  var code = consoleLanguage();
  var select = document.getElementById("console-language");
  if (select && select.value !== code) select.value = code;
}

function setConsoleLanguage(code) {
  if (!consoleLanguageDictionaries[code]) code = CONSOLE_DEFAULT_LANGUAGE;
  try {
    localStorage.setItem(CONSOLE_LANGUAGE_STORAGE_KEY, code);
  } catch (_) {}
  document.documentElement.lang = code;
  var title = document.querySelector("title");
  if (title) {
    var sourceTitle = title.getAttribute("data-i18n-source") || title.textContent;
    document.title = consoleTranslateValue(sourceTitle, code);
  }
  consoleApplyLanguage(document.body);
  consoleSyncLanguageControls();
  try {
    document.dispatchEvent(new CustomEvent("console-language-change", { detail: { language: code } }));
  } catch (_) {}
}

function consoleQueryLanguage() {
  try {
    var params = new URLSearchParams(window.location.search);
    var requested = params.get("lang");
    if (requested && consoleLanguageDictionaries[requested]) return requested;
  } catch (_) {}
  return "";
}

function initializeConsoleLanguage() {
  var requested = consoleQueryLanguage();
  if (requested) {
    try {
      localStorage.setItem(CONSOLE_LANGUAGE_STORAGE_KEY, requested);
    } catch (_) {}
  }
  var code = requested || consoleStoredLanguage() || consoleDetectLanguage();
  if (!consoleLanguageDictionaries[code]) code = CONSOLE_DEFAULT_LANGUAGE;
  if (code !== CONSOLE_DEFAULT_LANGUAGE || consoleStoredLanguage()) {
    try {
      localStorage.setItem(CONSOLE_LANGUAGE_STORAGE_KEY, code);
    } catch (_) {}
  }
  document.documentElement.lang = code;
  var select = document.getElementById("console-language");
  if (select) {
    select.value = code;
    select.addEventListener("change", function () {
      setConsoleLanguage(select.value);
    });
  }
  var title = document.querySelector("title");
  if (title && !title.getAttribute("data-i18n-source")) {
    title.setAttribute("data-i18n-source", title.textContent);
  }
  var sourceTitle = title ? title.getAttribute("data-i18n-source") : document.title;
  document.title = consoleTranslateValue(sourceTitle, code);
  consoleApplyLanguage(document.body);
  consoleObserveLanguage();
}
