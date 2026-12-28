const path = require('path');
const CopyWebpackPlugin = require('copy-webpack-plugin');

// Grafana-provided modules that must be externalized (not bundled). Grafana
// exposes them as AMD modules at runtime.
const GRAFANA_EXTERNALS = [
  'lodash',
  'moment',
  'react',
  'react-dom',
  'react-redux',
  'redux',
  'rxjs',
  'react-router',
  'react-router-dom',
  '@emotion/react',
  '@emotion/css',
  '@grafana/data',
  '@grafana/runtime',
  '@grafana/ui',
  '@grafana/schema',
  '@grafana/e2e-selectors',
];

module.exports = (env = {}) => {
  const production = env.production === true || env.production === 'true';

  return {
    mode: production ? 'production' : 'development',
    target: 'web',
    context: path.resolve(__dirname, '../../'),
    entry: './src/module.ts',
    output: {
      path: path.resolve(__dirname, '../../dist'),
      filename: 'module.js',
      library: { type: 'amd' },
      publicPath: 'public/plugins/zicode-grafana-assistant-app/',
      clean: true,
    },
    devtool: production ? false : 'source-map',
    resolve: {
      extensions: ['.ts', '.tsx', '.js', '.jsx'],
    },
    module: {
      rules: [
        {
          test: /\.tsx?$/,
          exclude: /node_modules/,
          use: {
            loader: 'ts-loader',
            options: { transpileOnly: true },
          },
        },
        {
          test: /\.css$/,
          use: ['style-loader', 'css-loader'],
        },
        {
          test: /\.(png|jpe?g|gif|svg|woff2?|ttf|eot)$/,
          type: 'asset/resource',
        },
      ],
    },
    externals: [
      function ({ request }, callback) {
        if (request && GRAFANA_EXTERNALS.includes(request)) {
          return callback(null, request);
        }
        callback();
      },
    ],
    plugins: [
      new CopyWebpackPlugin({
        patterns: [
          { from: 'src/plugin.json', to: '.' },
          { from: 'src/img', to: 'img', noErrorOnMissing: true },
          { from: 'README.md', to: '.', noErrorOnMissing: true },
        ],
      }),
    ],
  };
};
