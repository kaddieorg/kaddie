import js from '@eslint/js';
import react from 'eslint-plugin-react';
import reactHooks from 'eslint-plugin-react-hooks';
import globals from 'globals';
import tseslint from 'typescript-eslint';

import kaddie from './eslint-rules/index.js';

export default tseslint.config(
  { ignores: ['dist', 'node_modules'] },
  js.configs.recommended,
  {
    files: ['src/**/*.{ts,tsx}'],
    extends: [...tseslint.configs.recommended, react.configs.flat.recommended, react.configs.flat['jsx-runtime']],
    languageOptions: { globals: globals.browser },
    plugins: { 'react-hooks': reactHooks, kaddie },
    settings: { react: { version: 'detect' } },
    rules: {
      ...reactHooks.configs.recommended.rules,
      'kaddie/no-unsafe-render': 'error',
    },
  },
  {
    files: ['src/**/*.{ts,tsx}'],
    // src/prefs/theme.ts keeps the light/dark choice in localStorage. It is the one file that may; tokens never go there.
    ignores: ['src/**/*.test.{ts,tsx}', 'src/test/**', 'src/test-setup.ts', 'src/prefs/theme.ts'],
    rules: {
      'no-restricted-globals': [
        'error',
        { name: 'localStorage', message: 'Tokens never go in localStorage: use sessionStorage through auth/tokens.' },
        { name: 'indexedDB', message: 'Tokens never go in IndexedDB.' },
      ],
      'no-restricted-syntax': [
        'error',
        {
          selector: "MemberExpression[property.name=/^(localStorage|indexedDB)$/]",
          message: 'Nothing here may use localStorage or IndexedDB (ui §4.4).',
        },
        {
          selector: "MemberExpression[object.name='document'][property.name='cookie']",
          message: 'Nothing here may use cookies (ui §4.4).',
        },
      ],
    },
  },
  {
    files: ['*.config.{js,ts}', 'eslint-rules/**/*.js', 'scripts/**/*.mjs'],
    languageOptions: { globals: globals.node },
  },
  {
    files: ['public/**/*.js'],
    languageOptions: { globals: globals.browser, sourceType: 'script' },
  },
  {
    files: ['vite.config.ts'],
    extends: tseslint.configs.recommended,
  },
);
