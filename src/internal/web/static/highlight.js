// Syntax colouring for code the console shows as documentation: the code
// blocks of the docs pages and the Connect page (pre[data-lang]) and the
// syntax line of Explore. It never touches the Console, key values or any
// other user data: only elements the templates mark with data-lang.
//
// Each language is a short list of token rules joined into one regular
// expression; the shell has a small line scanner so it can tell a command
// from its arguments. The code is rebuilt from text nodes and <span>s (no
// innerHTML), so the pre's textContent, which Copy reads, stays the exact
// plain text. Without JavaScript the code is shown uncoloured. Loaded as an
// external file because the CSP forbids inline scripts.
(function () {
  "use strict";

  var DQ = '"(?:\\\\.|[^"\\\\\\n])*"';
  var SQ = "'(?:\\\\.|[^'\\\\\\n])*'";
  var BQ = "`[^`]*`";
  var SLASH = "//[^\\n]*";
  var BLOCK = "/\\*[\\s\\S]*?\\*/";
  var HASH = "#[^\\n]*";
  var NUM = "\\b\\d[\\d_]*(?:\\.\\d+)?(?:[eE][+-]?\\d+)?\\b";
  var TYPE = "\\b[A-Z][A-Za-z0-9_]*\\b";
  var CALL = "\\b[A-Za-z_][A-Za-z0-9_]*(?=\\()";
  var BRACKETS = "[{}()\\[\\];,]";

  // words returns a rule source matching any of the space-separated words.
  function words(list) {
    return "\\b(?:" + list.split(" ").join("|") + ")\\b";
  }

  // Classes: k keyword, f function or command, t type, s string, n number or
  // constant, c comment, m annotation or flag, v variable, p punctuation.
  var langs = {
    go: [["c", SLASH], ["c", BLOCK], ["s", DQ], ["s", BQ], ["s", SQ],
      ["k", words("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var")],
      ["n", words("true false nil iota")],
      ["t", words("string int int64 uint64 float64 bool byte rune error any")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    java: [["c", SLASH], ["c", BLOCK], ["s", DQ], ["s", SQ], ["m", "@[A-Za-z]\\w*"],
      ["k", words("abstract boolean break byte case catch char class continue default do double else enum extends final finally float for if implements import instanceof int interface long new package private protected public return short static super switch this throw throws try void while var")],
      ["n", words("true false null")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    kotlin: [["c", SLASH], ["c", BLOCK], ["s", DQ], ["m", "@[A-Za-z]\\w*"],
      ["k", words("fun val var class object if else when for while return import package try catch finally throw in is as this")],
      ["n", words("true false null")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    js: [["c", SLASH], ["c", BLOCK], ["s", DQ], ["s", SQ], ["s", BQ],
      ["k", words("import from export default const let var function return if else for while new await async class extends this typeof of in")],
      ["n", words("true false null undefined")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    php: [["m", "<\\?php"], ["c", SLASH], ["c", BLOCK], ["s", DQ], ["s", SQ], ["v", "\\$[A-Za-z_]\\w*"],
      ["k", words("require require_once include use new echo return function class if else foreach as fn")],
      ["n", words("true false null")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    ruby: [["c", HASH], ["s", DQ], ["s", SQ], ["n", ":[a-z_]\\w*"], ["m", "\\b[a-z_]\\w*:(?!:)"],
      ["k", words("require def end do if else elsif unless class module return self")],
      ["n", words("true false nil")],
      ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    rust: [["c", SLASH], ["c", BLOCK], ["s", DQ], ["m", "#\\[[^\\]\\n]*\\]"], ["f", "\\b[a-z_]\\w*!"],
      ["k", words("use fn let mut match async await return if else for in struct impl pub mod crate self as where move ref loop while")],
      ["n", words("true false")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    csharp: [["c", SLASH], ["c", BLOCK], ["s", DQ],
      ["k", words("using var new await async return public private static class void string int bool if else namespace")],
      ["n", words("true false null")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    python: [["c", HASH], ["s", DQ], ["s", SQ],
      ["k", words("import from as def return if elif else for while in not and or is class with try except finally raise lambda pass")],
      ["n", words("True False None")],
      ["f", CALL], ["t", TYPE], ["n", NUM], ["p", BRACKETS]],
    xml: [["c", "<!--[\\s\\S]*?-->"], ["k", "</?[\\w.:-]+"], ["p", "/?>"], ["t", "\\b[\\w:-]+(?==)"], ["s", DQ], ["s", SQ]],
    json: [["t", DQ + "(?=\\s*:)"], ["s", DQ], ["n", words("true false null")], ["n", NUM], ["p", BRACKETS]],
    conf: [["c", "^[ \\t]*#[^\\n]*"], ["k", "^[ \\t]*[A-Za-z_][\\w.-]*"], ["v", "\\$\\{[^}\\n]*\\}"], ["s", DQ], ["s", SQ],
      ["n", "\\b\\d+(?:\\.\\d+)?(?:[kmgKMG][bB]?|ms|s)?\\b"]],
    yaml: [["c", "(?:^|[ \\t])#[^\\n]*"], ["k", "^[ \\t]*(?:- )?[\\w.-]+(?=:)"], ["s", DQ], ["s", SQ],
      ["n", words("true false yes no null")], ["n", NUM]],
    dockerfile: [["c", "^[ \\t]*#[^\\n]*"], ["k", "^[ \\t]*[A-Z]+\\b"], ["m", "--[\\w-]+"], ["v", "\\$\\{?\\w+\\}?"], ["s", DQ], ["s", SQ]],
    // Redis commands: the command at the start of a line and every
    // upper-case option after it; keys and values stay plain.
    redis: [["s", DQ], ["s", SQ], ["f", "^[ \\t]*[A-Za-z][\\w.-]*"], ["k", "\\b[A-Z][A-Z0-9_]+\\b"],
      ["n", "(?<![\\w:.-])-?\\d+(?:\\.\\d+)?(?![\\w:])"]],
    // Explore's syntax line: the command and its keywords, with the
    // brackets and bars of optional parts quietened.
    syntax: [["f", "^[ \\t]*[A-Z][\\w.-]*"], ["k", "\\b[A-Z][A-Z0-9_-]+\\b"], ["p", "\\.\\.\\.|[\\[\\]|{}]"]]
  };

  var compiled = {};

  // compile joins a language's rules into one global, multi-line regex with
  // one capture group per rule, and keeps the classes in the same order.
  function compile(name) {
    if (!compiled[name]) {
      var rules = langs[name];
      compiled[name] = {
        re: new RegExp(rules.map(function (r) { return "(" + r[1] + ")"; }).join("|"), "gm"),
        classes: rules.map(function (r) { return r[0]; })
      };
    }
    return compiled[name];
  }

  // tokenize splits text into [class, text] pairs; class "" is plain.
  function tokenize(name, text) {
    var c = compile(name);
    var out = [];
    var last = 0;
    var m;
    c.re.lastIndex = 0;
    while ((m = c.re.exec(text)) !== null) {
      if (m[0] === "") {
        c.re.lastIndex++;
        continue;
      }
      if (m.index > last) {
        out.push(["", text.slice(last, m.index)]);
      }
      for (var i = 1; i < m.length; i++) {
        if (m[i] !== undefined) {
          out.push([c.classes[i - 1], m[0]]);
          break;
        }
      }
      last = m.index + m[0].length;
    }
    if (last < text.length) {
      out.push(["", text.slice(last)]);
    }
    return out;
  }

  var shellToken = /(#[^\n]*)|("(?:\\.|[^"\\])*")|('[^']*')|(\$\{?[A-Za-z_]\w*\}?|\$\d)|(&&|\|\||[|;&])|(\\\n)|(\n)|([ \t]+)|([^\s"'$|;&]+)/g;
  var shellKeywords = { "for": 1, "in": 1, "do": 1, "done": 1, "if": 1, "then": 1, "else": 1, "fi": 1, "while": 1, "export": 1, "read": 1 };
  var shellCommandNext = { "do": 1, "then": 1, "else": 1 };

  // tokenizeShell colours a shell script: comments, strings, variables,
  // flags, and the command word at the start of each command (after a line
  // break that is not a continuation, a ; && || | or do/then/else).
  function tokenizeShell(text) {
    var out = [];
    var atCommand = true;
    var prevSpace = true;
    var m;
    shellToken.lastIndex = 0;
    while ((m = shellToken.exec(text)) !== null) {
      var t = m[0];
      if (m[1] !== undefined && prevSpace) {
        out.push(["c", t]);
      } else if (m[1] !== undefined) {
        out.push(["", t]); // a # inside a word, as in a URL fragment
      } else if (m[2] !== undefined || m[3] !== undefined) {
        out.push(["s", t]);
        atCommand = false;
      } else if (m[4] !== undefined) {
        out.push(["v", t]);
      } else if (m[5] !== undefined) {
        out.push(["p", t]);
        atCommand = true;
      } else if (m[6] !== undefined) {
        out.push(["p", "\\"]);
        out.push(["", "\n"]);
      } else if (m[7] !== undefined) {
        out.push(["", t]);
        atCommand = true;
      } else if (m[8] !== undefined) {
        out.push(["", t]);
      } else {
        if (atCommand && shellKeywords[t]) {
          out.push(["k", t]);
          atCommand = !!shellCommandNext[t];
        } else if (atCommand && /^[A-Za-z_]\w*=/.test(t)) {
          out.push(["v", t]); // an assignment; the command may follow
        } else if (atCommand) {
          out.push(["f", t]);
          atCommand = false;
        } else if (shellKeywords[t] && !shellCommandNext[t]) {
          out.push(["k", t]);
        } else if (prevSpace && /^--?[A-Za-z][\w-]*$/.test(t)) {
          out.push(["m", t]);
        } else {
          out.push(["", t]);
        }
      }
      prevSpace = m[7] !== undefined || m[8] !== undefined || m[6] !== undefined;
    }
    return out;
  }

  // paint replaces the code element's content with coloured spans.
  function paint(pre) {
    var lang = pre.getAttribute("data-lang");
    if (pre.hasAttribute("data-painted") || (lang !== "shell" && !langs[lang])) {
      return;
    }
    var target = pre.querySelector("code") || pre;
    var text = target.textContent;
    var tokens = lang === "shell" ? tokenizeShell(text) : tokenize(lang, text);
    var frag = document.createDocumentFragment();
    tokens.forEach(function (tk) {
      if (tk[0] === "") {
        frag.appendChild(document.createTextNode(tk[1]));
        return;
      }
      var span = document.createElement("span");
      span.className = "tk-" + tk[0];
      span.textContent = tk[1];
      frag.appendChild(span);
    });
    target.textContent = "";
    target.appendChild(frag);
    pre.setAttribute("data-painted", "");
  }

  // paintIn colours every marked block inside root.
  function paintIn(root) {
    if (root.matches && root.matches("pre[data-lang]")) {
      paint(root);
    }
    root.querySelectorAll("pre[data-lang]").forEach(paint);
  }

  paintIn(document);
  // Explore swaps its panel in with htmx; colour the new syntax line.
  document.addEventListener("htmx:load", function (ev) {
    if (ev.target && ev.target.querySelectorAll) {
      paintIn(ev.target);
    }
  });
})();
