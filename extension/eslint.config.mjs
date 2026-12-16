import Module, { createRequire } from "node:module";

// typescript@7.0.2 (native tsgo) does not expose the JS compiler API yet;
// resolve `typescript` to the side-by-side TypeScript 6 API for typescript-eslint.
const req = createRequire(import.meta.url);
const ts6Path = req.resolve("typescript-ts6");
const origResolve = Module._resolveFilename;
Module._resolveFilename = function (request, parent, isMain, options) {
  if (request === "typescript") {
    return ts6Path;
  }
  return origResolve.call(this, request, parent, isMain, options);
};

const { default: js } = await import("@eslint/js");
const { default: tseslint } = await import("typescript-eslint");

export default tseslint.config(
  {
    ignores: ["dist-chrome/**", "dist-safari/**", "node_modules/**"],
  },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  {
    linterOptions: {
      reportUnusedDisableDirectives: "error",
    },
    rules: {
      "no-undef": "off",
      "no-useless-assignment": "off",
      "preserve-caught-error": "off",
      "@typescript-eslint/no-unused-vars": [
        "error",
        {
          argsIgnorePattern: "^_",
          varsIgnorePattern: "^_",
          caughtErrorsIgnorePattern: "^_",
        },
      ],
    },
  },
  {
    files: ["**/*.d.ts"],
    rules: {
      "no-var": "off",
    },
  },
  {
    files: ["test/**/*.ts"],
    rules: {
      "@typescript-eslint/no-this-alias": "off",
      "no-control-regex": "off",
    },
  },
);
