import { useState } from "react";
import Visibility from "@mui/icons-material/Visibility";
import VisibilityOff from "@mui/icons-material/VisibilityOff";
import { IconButton } from "@mui/material";
import { Source } from "types/Source/Source";

type MaskedTextProps = {
  source: Source;
};

const mask = (connStr: string) => {
  if (connStr.includes("://")) {
    return connStr.replace(
      /((postgresql|postgres):\/\/[^:]+:)([^@]+)(@.*)/,
      (_, start, __, pass, end) => `${start}${"•".repeat(8)}${end}`
    );
  } else {
    return connStr.replace(
      /(Password=)[^;]+(;|$)/i, (_, start, end) => `${start}${"•".repeat(8)}${end}`
    );
  }
};

const PLACEHOLDER = "xxxxx";

export const MaskConnectionString = ({ source }: MaskedTextProps) => {
  const [unmask, setUnmask] = useState(false);

  const handleUnmask = () => setUnmask(!unmask);

  // the server already hides the password (--web-write-only-passwords)
  if (source.ConnStr.includes(PLACEHOLDER)) {
    return <span>{source.ConnStr}</span>;
  }

  return (
    <>
      <span>{unmask ? source.ConnStr : mask(source.ConnStr)}</span>
      <IconButton title={unmask ? "Hide password" : "Show password"} onClick={handleUnmask}>
        {
          unmask ? <VisibilityOff /> : <Visibility />
        }
      </IconButton>
    </>
  );
};
