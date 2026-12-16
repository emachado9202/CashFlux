// electron-builder config for a build that opens a CashFlux server
// (desktop-config.json → serverURL) instead of the bundled web app: the same
// config as package.json's "build", without copying ../web into the package.
const { build } = require("./package.json");

const { extraResources, ...config } = build;

module.exports = config;
