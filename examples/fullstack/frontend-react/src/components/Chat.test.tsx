import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { Chat } from "./Chat";

const msgs = [
  { id: "2-0", name: "bob", text: "second", ts: 2 },
  { id: "1-0", name: "ann", text: "first", ts: 1 },
];

describe("Chat", () => {
  it("is read-only when logged out", () => {
    render(<Chat messages={msgs} onSend={null} />);
    expect(screen.queryByLabelText("Message")).toBeNull();
    expect(screen.getAllByRole("listitem")[0]).toHaveTextContent("bob second");
  });

  it("sends, clears the box, and shows rate-limit errors", async () => {
    const onSend = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("slow down"));
    render(<Chat messages={[]} onSend={onSend} />);
    const box = screen.getByLabelText("Message") as HTMLInputElement;

    fireEvent.change(box, { target: { value: "hello" } });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(box.value).toBe(""));
    expect(onSend).toHaveBeenCalledWith("hello");

    fireEvent.change(box, { target: { value: "again" } });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect(await screen.findByText("slow down")).toBeInTheDocument();
  });
});
