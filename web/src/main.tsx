import '@astryxdesign/core/reset.css';
import '@astryxdesign/core/astryx.css';
import {Theme} from '@astryxdesign/core/theme';
import {createRoot} from 'react-dom/client';
import App from './App';
import {defaultThemeSlug, themes} from './astryx-themes';

const root = document.getElementById('app');
if (root) {
  createRoot(root).render(
    <Theme theme={themes[defaultThemeSlug]}>
      <App />
    </Theme>,
  );
}
