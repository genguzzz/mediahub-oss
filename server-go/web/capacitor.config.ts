import type { CapacitorConfig } from '@capacitor/cli'

// iOS app shell around the same web build. appId is a placeholder: the real bundle id comes from the
// instance config when the native project is generated and is never committed.
const config: CapacitorConfig = {
  appId: 'com.example.mediahub',
  appName: '影库',
  webDir: 'dist',
  backgroundColor: '#000000',
  ios: { contentInset: 'never', backgroundColor: '#000000', scrollEnabled: true, allowsLinkPreview: false },
  plugins: {
    SplashScreen: { launchShowDuration: 0, launchAutoHide: true, backgroundColor: '#000000' },
    StatusBar: { style: 'DARK', overlaysWebView: false, backgroundColor: '#000000' },
  },
}

export default config
