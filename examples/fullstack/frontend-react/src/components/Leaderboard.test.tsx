import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { Leaderboard } from "./Leaderboard";

describe("Leaderboard", () => {
  it("lists players in rank order and highlights the viewer", () => {
    const board = {
      top: [
        { rank: 1, name: "bob", score: 80 },
        { rank: 2, name: "ann", score: 50 },
      ],
      me: { rank: 2, name: "ann", score: 50 },
    };
    render(<Leaderboard board={board} me="ann" />);
    const rows = screen.getAllByRole("listitem");
    expect(rows.map((r) => r.textContent)).toEqual(["1bob80", "2ann50"]);
    expect(rows[1]).toHaveClass("me");
    expect(screen.getByTestId("my-rank")).toHaveTextContent("You are #2 with 50");
  });

  it("shows an empty state", () => {
    render(<Leaderboard board={{ top: [], me: null }} me={null} />);
    expect(screen.getByText(/no scores yet/i)).toBeInTheDocument();
  });
});
