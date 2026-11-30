import { defineConfig, globalIgnores } from "eslint/config";
import nextVitals from "eslint-config-next/core-web-vitals";

export default defineConfig([
  ...nextVitals,
  {
    // eslint-config-next 16 ships eslint-plugin-react-hooks 7, whose React
    // Compiler rules were not part of the Next 15 lint set. Existing code has
    // 38 findings for the three rules below; fixing them changes component
    // render behaviour, so they are tracked separately instead of in the
    // Next 16 upgrade. Every other react-hooks 7 rule stays enabled.
    rules: {
      "react-hooks/set-state-in-effect": "off",
      "react-hooks/purity": "off",
      "react-hooks/refs": "off"
    }
  },
  globalIgnores([".next/**", "out/**", "build/**", "next-env.d.ts"])
]);
